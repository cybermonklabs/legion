"""Exercise the relevance judge against loopback and a local Dispatch stand-in."""

import gzip
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import threading
import traceback
import unittest
from collections import deque
from contextlib import redirect_stderr, redirect_stdout
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest import mock
from uuid import uuid4

from dispatch_read import SEARCH_USER_AGENT
from quality_gate import compare, print_comparison
import quality_judge
import quality_score
import score_set
from quality_judge import Judge, JudgePrompt, model_family
from quality_run import read_saved_run, write_saved_run
from quality_score_test import STAMP, answer, request
from quality_set import REFERENCE_SET_ISSUE, read_set
from quality_set_test import DOC, ISSUE, ITEM, agent, context, data, header, held_out, json_lines, person, sourced

# Each bootstrap interval takes quality_score.BOOTSTRAP_RESAMPLES (2,000) resamples, most of an
# in-process call's time. No case reads an interval, the count or the "N resamples" line, so the
# in-process calls take this many; the case that starts the program keeps 2,000.
IN_PROCESS_RESAMPLES = 40

SET_MODEL = "claude-opus-5-5"
OTHER_MODEL = "openai/gpt-6.2-sol"
PROMPT = '''# Relevance rubric

## System

```
Give each parcel result a grade.
```

## User

```
Query: {query}
Project: {project}
Context:
"""
{context}
"""
Item:
{item_text}
End item.
Answer: {"score": 2}
```

## Fields

The item is a parcel record.
'''
EXTRA_A = "issue:ACME-2"
EXTRA_B = "issue:ACME-3"

STAND_IN = '''import json, os, pathlib, sys
root = pathlib.Path(os.environ["ARTIFACTS"])
args = sys.argv[1:]
assert args[0] == "artifact" and "--force" in args
with (root / "writes.jsonl").open("a") as log:
    log.write(json.dumps({"argv": args, "stdin": sys.stdin.read()}) + "\\n")
name = args[args.index("--name") + 1]
issue = args[args.index("--issue") + 1]
number = len(list(root.glob(f"{issue}.*.{name}"))) + 1
path = pathlib.Path(args[args.index("--path") + 1])
(root / f"{issue}.{number}.{name}").write_bytes(path.read_bytes())
'''


class JudgeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.issue = ISSUE
        self.key = "sentinel-" + uuid4().hex
        self.token_file = Path(self.enterContext(tempfile.TemporaryDirectory())) / "token"
        self.token_file.write_text(self.key, encoding="utf-8")
        self.calls = []
        self.reads = []
        self.held_id = next(qid for n in range(4, 20) if held_out(qid := f"A{n:03d}"))
        self.script = deque()
        self.invalid_requests = []
        self.reply = lambda payload: '```json\n{"score": 2}\n```'
        executable = self.directory / "dispatch"
        executable.write_text(f"#!{sys.executable}\n{STAND_IN}", encoding="utf-8")
        executable.chmod(0o700)
        prompt_path = "/api/v1/artifacts/parcel-rubric/text"
        self.routes = {prompt_path: {"markdown": PROMPT},
                       f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []}}
        self.documents = [{"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"}]
        self.put("set-v1.jsonl.gz", self.set_bytes())
        self.put("judge2-sample-v1.jsonl", json_lines(
            {"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": 3},
            {"pair": f"A002|{ITEM}", "model": OTHER_MODEL, "score": 1},
        ))
        for index in range(1, 15):
            key = f"ACME-{index}"
            self.routes[f"/api/v1/issues/{key}"] = {"key": key, "status": "todo", "title": f"Parcel {index}"}
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def respond(self, status, data):
                if not isinstance(data, bytes):
                    data = json.dumps(data).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.headers.get("User-Agent") != SEARCH_USER_AGENT:
                    fixture.invalid_requests.append("Dispatch User-Agent")
                fixture.reads.append(self.path)
                route = self.path
                prefix = f"/api/v1/issues/{fixture.issue}/artifacts"
                if route == prefix:
                    self.respond(200, fixture.index())
                elif route.startswith(prefix + "/"):
                    slug, _, number = route.removeprefix(prefix + "/").split("/")
                    match = next((entry for entry in fixture.index() if entry.get("slug") == slug), None)
                    if match is None:
                        self.respond(404, {})
                        return
                    self.respond(200, (fixture.directory / f"{fixture.issue}.{number}.{match['name']}").read_bytes())
                elif route in fixture.routes:
                    self.respond(200, fixture.routes[route])
                else:
                    self.respond(404, {})

            def do_POST(self):
                if self.headers.get("User-Agent") != SEARCH_USER_AGENT:
                    fixture.invalid_requests.append("gateway User-Agent")
                if self.path != "/v1/chat/completions" or self.headers.get("Authorization") != "Bearer " + fixture.key:
                    fixture.invalid_requests.append("invalid gateway path or authorization")
                    self.respond(401, {})
                    return
                payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                fixture.calls.append(payload)
                if fixture.script:
                    status, content = fixture.script.popleft()
                else:
                    status, content = 200, fixture.reply(payload)
                if status != 200:
                    self.respond(status, {"error": content})
                else:
                    if isinstance(content, dict):
                        self.respond(200, {"choices": [content]})
                        return
                    self.respond(200, {"choices": [{"message": {"content": content}}]})

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .05}, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.url = f"http://127.0.0.1:{server.server_port}"
        self.env = {**os.environ, "DISPATCH_URL": self.url, "DISPATCH_TOKEN_FILE": "",
                    "DISPATCH_TOKEN": "stand-in-dispatch", "DISPATCH_BIN": str(executable),
                    "ARTIFACTS": str(self.directory), "TMPDIR": str(self.directory), "NO_PROXY": "127.0.0.1",
                    "no_proxy": "127.0.0.1", "ANTHROPIC_BASE_URL": self.url}

    def set_bytes(self):
        rows = [agent(qid, pool={ITEM: 1 if qid == "A002" else 3}, opened=[ITEM])
                for qid in ("A001", "A002", "A003", self.held_id)] + [person()]
        return data(*rows)

    def put(self, name, contents, *, version=1):
        (self.directory / f"{self.issue}.{version}.{name}").write_bytes(contents)

    def index(self):
        files = {}
        for path in sorted(self.directory.glob(f"{self.issue}.*")):
            _, number, name = path.name.split(".", 2)
            slug = name.replace(".", "-")
            file = files.setdefault(name, {"name": name, "slug": slug, "kind": "file", "versions": []})
            file["versions"].append({"number": int(number), "token": "sha256:" + hashlib.sha256(path.read_bytes()).hexdigest()})
        return [*self.documents, *files.values()]

    def command(self, *args, expected=0, program=False):
        argv = ["score_set.py", *args]
        if program:
            completed = subprocess.run([sys.executable, *argv], env=self.env,
                                       stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=15)
            out, err, status = completed.stdout, completed.stderr, completed.returncode
        else:
            out, err, status = self.call(argv)
        for text in (out, err, *argv):
            self.assertNotIn(self.key, text)
        self.assertEqual(status, expected, err)
        self.assertEqual(self.invalid_requests, [])
        for path in self.directory.rglob("*"):
            if path.is_file():
                self.assertNotIn(self.key.encode(), path.read_bytes(), str(path))
        return out, err

    def call(self, argv):
        """Run score_set in this process as `python3 score_set.py` would run.

        A new interpreter and its imports for each of this target's calls would be much of its time. So
        the call gives score_set what a new program gets: the case's environment, its own argv,
        empty standard input for it and for the programs it starts, and a temporary directory read
        from the case's TMPDIR, since tempfile keeps the first one it finds. It turns the outcome
        into an exit status as the interpreter does, and puts back what it changed.
        """
        out, err = io.StringIO(), io.StringIO()
        argv_before, cwd, tempdir = sys.argv, os.getcwd(), tempfile.tempdir
        stdin = os.dup(0)
        null = os.open(os.devnull, os.O_RDONLY)
        os.dup2(null, 0)
        os.close(null)
        sys.argv, tempfile.tempdir = argv, None
        try:
            with (mock.patch.dict(os.environ, self.env, clear=True), mock.patch.object(sys, "stdin", io.StringIO()),
                  mock.patch.object(quality_score, "BOOTSTRAP_RESAMPLES", IN_PROCESS_RESAMPLES),
                  redirect_stdout(out), redirect_stderr(err)):
                try:
                    status = score_set.main()
                except SystemExit as stop:
                    status = stop.code
                except Exception:
                    traceback.print_exc()
                    status = 1
                if status is not None and not isinstance(status, int):
                    print(status, file=sys.stderr)
                    status = 1
        finally:
            os.dup2(stdin, 0)
            os.close(stdin)
            sys.argv, tempfile.tempdir = argv_before, tempdir
            os.chdir(cwd)
        return out.getvalue(), err.getvalue(), status or 0

    def write_run(self, path, line):
        set_path = self.directory / f"{self.issue}.1.set-v1.jsonl.gz"
        queries = read_set(set_path.read_bytes(), self.issue).queries
        lines = [line, *(answer(query.id) for query in queries if query.id != line["id"])]
        write_saved_run(path, {"mode": "full", "set_version": 1}, lines)

    def score(self, *args, expected=0, line=None, models=("gemini-2",), save=False, program=False):
        path = self.directory / "run.gz"
        if line is None:
            line = answer("A001", EXTRA_A, EXTRA_B)
        self.write_run(path, line)
        tested = [word for model in models for word in ("--model-under-test", model)]
        saving = [] if save else ["--no-save"]
        return self.command("score", "--set-issue", ISSUE, "--run", f"trial={path}", "--cache",
                            str(self.directory / "cache"), "--gateway-token-file", str(self.token_file), *saving,
                            *tested, *args, expected=expected, program=program)

    def written(self):
        path = self.directory / "writes.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def judgment_writes(self):
        return [write for write in self.written()
                if write["argv"][write["argv"].index("--name") + 1].startswith("judgments-")]

    def kept(self, model):
        judge = Judge(model, JudgePrompt.parse(PROMPT))
        return self.directory / "cache" / "judgments" / ISSUE / judge.filename

    def artifact(self, model, version=1):
        judge = Judge(model, JudgePrompt.parse(PROMPT))
        return self.directory / f"{ISSUE}.{version}.{judge.filename}"

    def add_prompt(self, markdown):
        name, doc_id = "parcel-alternate.md", "parcel-alternate"
        self.documents.append({"kind": "doc", "name": name, "id": doc_id})
        path = f"/api/v1/artifacts/{doc_id}/text"
        self.routes[path] = {"markdown": markdown}
        return name, path

    def test_other_model_with_named_prompt_does_not_read_malformed_header_prompt(self):
        header_path = "/api/v1/artifacts/parcel-rubric/text"
        self.routes[header_path] = {"markdown": "# Missing prompt blocks"}
        name, path = self.add_prompt(PROMPT)
        run_model = "cohere/parcel-judge"
        out, _ = self.score("--judge-model", run_model, "--judge-prompt", name, line=answer("A001", ITEM))
        self.assertIn(f"Judge {run_model}@{JudgePrompt.parse(PROMPT).hash}:", out)
        self.assertIn(path, self.reads)
        self.assertNotIn(header_path, self.reads)

    def test_malformed_named_prompt_refusal_includes_document_name(self):
        name, _ = self.add_prompt("# Missing prompt blocks")
        _, err = self.score("--judge-prompt", name, expected=1, line=answer("A001", ITEM))
        self.assertIn(f"{name}: judge prompt: expected a fenced block under ## System", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_named_prompt_with_different_text_grades_the_pool_baseline_and_second_sample(self):
        system = "Grade the usefulness of the parcel result."
        markdown = PROMPT.replace("Give each parcel result a grade.", system).replace("Query:", "Parcel query:")
        name, path = self.add_prompt(markdown)
        prompt = JudgePrompt.parse(markdown)
        self.reply = lambda _: '{"score": 1}'
        query_set = read_set(self.set_bytes(), ISSUE)
        baseline = self.directory / "baseline.gz"
        full = [f"issue:ACME-{n}" for n in range(2, 13)]
        baseline.write_bytes(gzip.compress(json_lines(*(
            {"id": query.id, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 4, "degraded": None,
             "results": [[key, key[6:]] for key in full] if (mode, query.id) == ("full", "A001") else []}
            for mode in ("full", "keywords_only") for query in query_set.queries
        ))))
        out, _ = self.score("--judge-prompt", name, "--baseline", str(baseline), line=answer("A001", ITEM), save=True)
        self.assertIn(path, self.reads)
        self.assertIn("/api/v1/artifacts/parcel-rubric/text", self.reads)
        self.assertIn(f"/api/v1/issues/{ISSUE}/artifacts/judge2-sample-v1-jsonl/versions/1", self.reads)
        self.assertIn("Opened items graded 2 or 3: 0 of 4 graded", out)
        pool = {(query.id, key) for query in query_set.queries for key in query.pool}
        for model, pairs in ((SET_MODEL, pool | {("A001", key) for key in full[:10]}), (OTHER_MODEL, pool)):
            filename = f"judgments-{model.replace('/', '-')}-{prompt.hash}.jsonl"
            rows = list(map(json.loads, (self.directory / f"{ISSUE}.1.{filename}").read_bytes().splitlines()))
            self.assertCountEqual([(row["query"], row["item"], row["grade"]) for row in rows],
                                  [(qid, key, 1) for qid, key in pairs])
            queries = {query.id: query for query in query_set.queries}
            self.assertCountEqual(
                [call["messages"] for call in self.calls if call["model"] == model],
                [[{"role": "system", "content": system},
                  {"role": "user", "content": prompt.fill(queries[qid], f"Issue ACME-{n} [todo]: Parcel {n}")}]
                 for qid, key in pairs for n in [key.split("-")[-1]]],
            )

        self.documents.pop(0)
        self.reads.clear()
        out, _ = self.local_score("--judge-prompt", name, line=answer("A001", ITEM))
        self.assertIn(f"{SET_MODEL}@{prompt.hash}: 0 judge calls", out)
        self.assertIn("Opened items graded 2 or 3: 0 of 4 graded", out)
        self.assertNotIn(f"/api/v1/issues/{ISSUE}/artifacts/judge2-sample-v1-jsonl/versions/1", self.reads)

    def test_preview_fills_found_context_and_joins_version_one_by_id(self):
        later = self.directory / "later.gz"
        later.write_bytes(data(agent("A002", context=context(False)),
                               agent("A001", context=context(), filters={"project": "ACME"}), meta=header(2)))
        original = self.directory / f"{ISSUE}.1.set-v1.jsonl.gz"
        for path, qid, extra, slot, project in (
            (later, "A001", [], context()["text"], "ACME"),
            (later, "A002", [], "", "none"),
            (original, "A001", ["--context-file", str(later)], context()["text"], "none"),
        ):
            with self.subTest(file=path.name, qid=qid):
                out, _ = self.command("read-set", "--issue", ISSUE, "--file", str(path), "--show-prompt", qid, *extra)
                self.assertIn(f'Context:\n"""\n{slot}\n"""', out)
                self.assertIn(f"Project: {project}", out)
                self.assertIn("Item:\n<item text>\nEnd item.", out)
                self.assertIn('Answer: {"score": 2}', out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_two_missing_grades_write_one_version_and_are_reused(self):
        self.put("set-v2.jsonl.gz", data(agent("A001", context=context()), meta={**header(2), "judge_model": SET_MODEL}))
        out, _ = self.score("--set-version", "1", save=True)
        self.assertIn("2 judge calls; 0 unjudged pairs", out)
        self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa 1.000 over 2 pairs", out)
        writes = self.judgment_writes()
        self.assertEqual(len(writes), 1)
        argv = writes[0]["argv"]
        self.assertEqual(argv[argv.index("--issue") + 1], ISSUE)
        self.assertEqual(writes[0]["stdin"], "")
        self.assertEqual(len(self.calls), 2)
        for payload in self.calls:
            self.assertEqual(payload["model"], SET_MODEL)
            self.assertEqual([message["role"] for message in payload["messages"]], ["system", "user"])
            self.assertEqual(payload["messages"][0]["content"], "Give each parcel result a grade.")
            self.assertIn(context()["text"], payload["messages"][1]["content"])
        self.assertIn(f"{SET_MODEL}@{JudgePrompt.parse(PROMPT).hash}", out)
        grades = [json.loads(line) for line in self.artifact(SET_MODEL).read_bytes().splitlines()]
        self.assertCountEqual([(row["query"], row["item"], row["grade"]) for row in grades],
                              [("A001", EXTRA_A, 2), ("A001", EXTRA_B, 2)])
        for row in grades:
            self.assertEqual(row["model"], SET_MODEL)
            self.assertEqual(row["prompt"], hashlib.sha256((JudgePrompt.parse(PROMPT).system + "\n" +
                                                           JudgePrompt.parse(PROMPT).user).encode()).hexdigest()[:12])
            self.assertRegex(row["at"], r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:Z|\+00:00)$")
        self.calls.clear()
        out, _ = self.score("--set-version", "1", save=True)
        self.assertIn("0 judge calls; 0 unjudged pairs", out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.judgment_writes(), writes)


        third = "issue:ACME-4"
        self.score("--set-version", "1", line=answer("A001", EXTRA_A, EXTRA_B, third), save=True)
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(len(self.judgment_writes()), 2)
        self.assertEqual(len(self.artifact(SET_MODEL, 2).read_bytes().splitlines()), 3)
        self.calls.clear()
        self.score("--set-version", "1", line=answer("A001", EXTRA_A, EXTRA_B, third), save=True)
        self.assertEqual(self.calls, [])
        self.assertEqual(len(self.judgment_writes()), 2)

    def test_no_save_uploads_nothing_and_keeps_new_grades_for_the_next_run(self):




        self.put("set-v2.jsonl.gz", data(agent("A001", context=context()), meta={**header(2), "judge_model": SET_MODEL}))
        out, _ = self.score("--set-version", "1")
        self.assertIn("2 judge calls; 0 unjudged pairs", out)
        self.assertEqual(self.written(), [])
        self.assertFalse(self.artifact(SET_MODEL).exists())
        self.assertIn(f"Kept 2 new grades in {self.kept(SET_MODEL)}", out)
        kept = [json.loads(line) for line in self.kept(SET_MODEL).read_bytes().splitlines()]
        self.assertCountEqual([(row["query"], row["item"], row["grade"]) for row in kept],
                              [("A001", EXTRA_A, 2), ("A001", EXTRA_B, 2)])
        self.calls.clear()
        out, _ = self.score("--set-version", "1")
        self.assertIn("0 judge calls; 0 unjudged pairs", out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_new_judge_grades_original_pools_both_baseline_modes_and_later(self):
        named = "issue:ACME-8"
        opened = "issue:ACME-14"
        p = {**person(), "named": [named], "pool": {named: 3}}
        self.put("set-v1.jsonl.gz", data(agent(pool={opened: 3}, opened=[opened]),
                                        agent("A002", pool={ITEM: 2}, opened=[ITEM]), p,
                                        meta={**header(), "judge_model": SET_MODEL}))
        baseline = self.directory / "baseline.gz"
        full = [f"issue:ACME-{index}" for index in range(1, 12)]
        baseline.write_bytes(gzip.compress(json_lines(*(
            {"id": qid, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 4,
             "degraded": None, "results": [[key, key[6:]] for key in keys]}
            for mode, hits in (("full", full), ("keywords_only", ["issue:ACME-12"]))
            for qid, keys in (("A001", hits), ("A002", []), ("P001", []))
        ))))

        def reply(payload):
            user = payload["messages"][1]["content"]
            grade = 1 if "Issue ACME-14 " in user else 2
            return json.dumps({"score": grade})

        self.reply = reply
        later = "issue:ACME-13"
        name, _ = self.add_prompt(PROMPT)
        out, _ = self.score("--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL, "--judge-prompt", name,
                            "--baseline", str(baseline), line=answer("A001", later), save=True)
        self.assertIn("/api/v1/artifacts/parcel-rubric/text", self.reads)
        self.assertIn(f"second judge {SET_MODEL}: linear weighted kappa 0.000 over 3 pairs", out)
        first = {(row["query"], row["item"]): row["grade"]
                 for row in map(json.loads, self.artifact(OTHER_MODEL).read_bytes().splitlines())}
        expected = {("A001", key) for key in (*full[:10], opened, "issue:ACME-12", later)} | {
            ("A002", ITEM), ("P001", named),
        }
        self.assertEqual(first.keys(), expected)
        self.assertEqual(sum(call["model"] == OTHER_MODEL for call in self.calls), len(expected))
        self.assertFalse(any(call["model"] == SET_MODEL for call in self.calls))
        self.assertEqual(first["A001", opened], 1)
        relevant_agent_pools = [qid for qid, key in (("A001", opened), ("A002", ITEM)) if first[qid, key] >= 2]
        self.assertEqual(relevant_agent_pools, ["A002"])
        self.assertIn("Opened items graded 2 or 3: 1 of 2 graded", out)
        self.assertIn("Named items graded 2 or 3: 1 of 1 graded", out)
        self.assertEqual(len(self.judgment_writes()), 1)
        self.assertFalse(self.artifact(SET_MODEL).exists())

    def test_no_judge_compares_a_new_judge_with_the_saved_second_judge_on_shared_pairs(self):
        run_model = "cohere/parcel-judge"
        prompt = JudgePrompt.parse(PROMPT)
        self.put("judge2-sample-v1.jsonl", json_lines({"pair": f"A003|{ITEM}", "model": OTHER_MODEL, "score": 0}))
        first_grades = quality_judge.pool_grades(read_set(self.set_bytes(), ISSUE))
        first_grades["A001", EXTRA_A] = 3
        second_grades = {("A001", ITEM): 3, ("A002", ITEM): 1, ("A001", EXTRA_A): 0}
        for model, grades in ((run_model, first_grades), (OTHER_MODEL, second_grades)):
            self.put(Judge(model, prompt).filename, json_lines(*(
                {"query": qid, "item": item, "grade": grade, "model": model, "prompt": prompt.hash, "at": STAMP}
                for (qid, item), grade in grades.items()
            )))
        out, _ = self.score("--judge-model", run_model, "--no-judge", line=answer("A001", EXTRA_A))
        self.assertIn(f"Judge {run_model}@{prompt.hash}: 0 judge calls", out)
        self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa 1.000 over 2 pairs", out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_run_judge_in_stored_second_judges_family_refuses_before_item_reads(self):
        run_model = "openai/gpt-4"
        out, err = self.score("--judge-model", run_model, expected=1, program=True)
        self.assertEqual(out, "")
        self.assertIn(f"stored second judge {OTHER_MODEL} shares the openai family with judge {run_model}", err)
        self.assertIn("--second-judge", err)
        self.assertFalse(any(path in self.reads for path in (f"/api/v1/issues/{key[6:]}"
                                                            for key in (ITEM, EXTRA_A, EXTRA_B))))
        self.assertFalse((self.directory / "cache").exists())
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_second_judge_override_grades_the_drawn_pairs_in_its_own_document(self):
        model, second = "openai/gpt-4", "cohere/parcel-judge"
        self.put("set-v1.jsonl.gz", data(
            agent(pool={ITEM: 3, EXTRA_A: 0}), agent("A002", pool={ITEM: 3}), meta={**header(), "judge_model": SET_MODEL}))
        self.reply = lambda payload: json.dumps({
            "score": 0 if "Issue ACME-2 " in payload["messages"][1]["content"] else 3,
        })
        out, _ = self.score("--judge-model", model, "--second-judge", second, line=answer("A001", EXTRA_B), save=True)
        self.assertIn(f"second judge {second}: linear weighted kappa 1.000 over 3 pairs", out)
        rows = list(map(json.loads, self.artifact(second).read_bytes().splitlines()))
        self.assertCountEqual([(row["query"], row["item"], row["grade"], row["model"]) for row in rows],
                              [("A001", ITEM, 3, second), ("A001", EXTRA_A, 0, second), ("A002", ITEM, 3, second)])
        self.assertEqual(sum(call["model"] == second for call in self.calls), 3)
        self.assertEqual(len(self.judgment_writes()), 2)

    def test_new_judge_grades_raw_baseline_hits_but_only_scored_trial_hits(self):
        excluded = "issue:ACME-4"
        self.routes[f"/api/v1/issues/{REFERENCE_SET_ISSUE}"]["children"] = [{"key": "ACME-4"}]
        self.routes["/api/v1/issues/ACME-4"]["children"] = []
        self.put("set-v1.jsonl.gz", data(agent(), agent("A003"), meta={**header(), "judge_model": SET_MODEL}))
        baseline = self.directory / "baseline.gz"
        baseline.write_bytes(gzip.compress(json_lines(*(
            {"id": qid, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 4,
             "degraded": None, "results": [[excluded, "ACME-4"]] if qid == "A001" else []}
            for mode in ("full", "keywords_only") for qid in ("A001", "A003")
        ))))
        self.score("--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL, "--baseline", str(baseline),
                   line=answer("A003", excluded, ITEM), save=True)
        rows = list(map(json.loads, self.artifact(OTHER_MODEL).read_bytes().splitlines()))
        self.assertEqual({row["query"] for row in rows if row["item"] == excluded}, {"A001"})

    def test_scoring_commands_require_explicit_models_or_none(self):
        commands = [("score",), ("outcome", "--later-full", "full.gz", "--later-keywords", "keywords.gz"),
                    ("production",), ("gate", "--issue", ISSUE, "--commit", "a" * 40)]
        for args in commands:
            for options in ((), ("--model-under-test", "none", "--model-under-test", "gemini-2")):
                with self.subTest(command=args[0], options=options):
                    out, err = self.command(*args, *options, expected=1)
                    self.assertEqual(out, "")
                    self.assertIn("--model-under-test", err)
                    self.assertIn("none", err)
                    self.assertEqual(len(err.splitlines()), 1)
        self.assertEqual(self.reads, [])
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_no_judge_also_checks_the_default_second_judge(self):
        (self.directory / f"{ISSUE}.1.judge2-sample-v1.jsonl").unlink()
        _, err = self.score("--no-judge", models=("gpt-4",), expected=1)
        self.assertRegex(err, "second judge .* shares the openai family")
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_failed_query_report_sorts_tuning_ids_and_counts_held_out(self):
        later_id = next(qid for qid in (f"A{n:03d}" for n in range(4, 20)) if not held_out(qid))
        ids = (later_id, "A003", self.held_id)
        self.put("set-v1.jsonl.gz", data(*(agent(qid) for qid in ids), meta={**header(), "judge_model": SET_MODEL}))
        path = self.directory / "failed.gz"
        write_saved_run(path, {"mode": "full", "set_version": 1}, [
            answer(qid, requests=[request(503), request(503)]) for qid in ids
        ])
        out, _ = self.command("score", "--set-issue", ISSUE, "--run", f"failed={path}", "--no-judge", "--no-save",
                              "--model-under-test", "gemini-2", "--cache", str(self.directory / "cache"))
        self.assertIn(f"Failed queries, tuning: A003, {later_id}", out)
        self.assertIn("Failed queries, held-out: 1", out)
        self.assertNotIn(self.held_id, out)

    def test_score_counts_a_timed_out_rerank_as_a_fallback(self):
        timed_out = answer("A001", ITEM, requests=[request() | {"rerank_fallback": "timed_out"}])
        out, _ = self.score("--no-judge", line=timed_out)
        self.assertIn("trial: degraded 0, rerank_fallback 1, failed 0\n", out)

    def test_family_refusal_precedes_gateway_calls_or_writes(self):
        for model, message in (("anthropic/claude-sonnet", "shares the anthropic family"),
                               ("openai/gpt-4", "second judge .* shares the openai family"),
                               ("unknown-parcel-model", "--model-under-test row 2: unknown model or route")):
            with self.subTest(model=model):
                _, err = self.score(models=("gemini-2", model), expected=1)
                self.assertRegex(err, message)
                if model == "unknown-parcel-model":
                    self.assertNotIn(model, err)
        _, err = self.score("--judge-model", "unknown-parcel-model", expected=1)
        self.assertIn("--judge-model: expected a known judge model", err)
        self.assertNotIn("unknown-parcel-model", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])
        for model, family in (("gpt-4", "openai"), ("o3", "openai"), ("text-embedding-3", "openai"),
                              ("text-embedding-004", "google"), ("gecko", "google"), ("gemini-2", "google"),
                              ("titan-2", "amazon"), ("nova", "amazon"), ("embed-english-v3", "cohere"),
                              ("cohere-rerank", "cohere"), ("voyage-v3", "voyage"), ("qwen3", "alibaba")):
            self.assertEqual(model_family(model), family)

    def test_moonshot_family_allows_all_candidates_and_refuses_moonshot_under_test(self):
        second = "kimi-k3.1-pro"
        for candidate, primary in (
            ("cohere/rerank-v4.0-pro", SET_MODEL),
            ("cohere/rerank-v4.0-fast", SET_MODEL),
            (SET_MODEL, OTHER_MODEL),
        ):
            with self.subTest(candidate=candidate):
                self.assertEqual(quality_judge._checked_second_judge(primary, (candidate,), second), second)
        with self.assertRaisesRegex(quality_judge.ScoreRefused, "moonshot family with a model under test"):
            quality_judge._checked_second_judge(SET_MODEL, ("moonshot/kimi-k2",), second)
        with self.assertRaisesRegex(quality_judge.ScoreRefused, "moonshot family with judge"):
            quality_judge._checked_second_judge("moonshot/kimi-k2", ("cohere/rerank-v4.0-pro",), second)

    def test_routed_model_family_checks_refuse_matches_and_unknown_routes(self):
        for model, family in (
            ("bedrock/anthropic.claude-sonnet", "anthropic"),
            ("bedrock/cohere.embed-english-v3", "cohere"),
            ("bedrock/amazon.titan-embed-v2", "amazon"),
            ("vertex_ai/gemini-2", "google"),
            ("vertex_ai/claude-sonnet", "anthropic"),
            ("openai/gpt-4", "openai"),
        ):
            with self.subTest(model=model):
                judge = f"{family}/judge"
                _, err = self.score("--judge-model", judge, models=(model,), expected=1)
                self.assertIn(f"judge {judge} shares the {family} family", err)
        _, err = self.score(models=("unknownroute/x",), expected=1)
        self.assertIn("--model-under-test row 1: unknown model or route", err)
        self.assertNotIn("unknownroute/x", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_other_judge_keeps_unjudged_first_hit_at_its_rank_and_retries_it(self):
        self.put("set-v1.jsonl.gz", data(agent("A003", pool={ITEM: 3}, opened=[ITEM]),
                                        meta={**header(), "judge_model": SET_MODEL}))
        main, change = (self.directory / name for name in ("main.gz", "change.gz"))
        self.write_run(main, answer("A003", ITEM))
        self.write_run(change, answer("A003", EXTRA_A, ITEM))

        def reply(payload):
            if "Issue ACME-2 " in payload["messages"][1]["content"]:
                return '{"score": true}'
            return '{"score": 2}'

        self.reply = reply
        options = ("score", "--set-issue", ISSUE, "--run", f"main={main}", "--run", f"change={change}",
                   "--compare", "main", "change", "--model-under-test", "gemini-2", "--judge-model", OTHER_MODEL,
                   "--second-judge", SET_MODEL,
                   "--gateway-token-file", str(self.token_file), "--cache", str(self.directory / "cache"), "--no-save")
        out, _ = self.command(*options)
        _, change_report = out.split("change: degraded")
        tuning = next(line for line in change_report.splitlines() if line.startswith("Part (a) tuning:"))
        self.assertIn("success@1 0.000", tuning)
        self.assertIn("MRR@10 0.500", tuning)
        self.assertIn("nDCG@10 (stored) 0.631", tuning)
        self.assertIn("1 unjudged pairs", out)
        self.assertIn(f"{OTHER_MODEL} A003 {EXTRA_A}: malformed answer", out)
        rows = list(map(json.loads, self.kept(OTHER_MODEL).read_bytes().splitlines()))
        grades = {(row["query"], row["item"]): row["grade"] for row in rows}
        self.assertEqual(grades, {("A003", ITEM): 2, ("A003", EXTRA_A): None})
        query_set = read_set((self.directory / f"{ISSUE}.1.set-v1.jsonl.gz").read_bytes(), ISSUE)
        report = io.StringIO()
        with redirect_stdout(report):
            print_comparison(compare(query_set, {"main": read_saved_run(main), "change": read_saved_run(change)},
                                     OTHER_MODEL, grades, []))
        self.assertIn("Lost first relevant hit, tuning: A003", report.getvalue())
        self.assertEqual(sum("Issue ACME-2 " in call["messages"][1]["content"] for call in self.calls), 2)

        self.calls.clear()
        self.reply = lambda payload: '{"score": 2}'
        out, _ = self.command(*options)
        self.assertIn("1 judge calls; 0 unjudged pairs", out)
        [retried] = self.calls
        self.assertIn("Issue ACME-2 ", retried["messages"][1]["content"])

    def test_malformed_is_retried_once_then_asked_again_by_a_later_run(self):
        self.script.extend([(200, '{"score": true}'), (200, self.key)])
        line = answer(self.held_id, EXTRA_A, ITEM)
        out, _ = self.score(line=line, save=True)
        self.assertEqual(len(self.calls), 2)
        self.assertIn("2 judge calls; 1 unjudged pairs", out)
        self.assertIn("unjudged pairs, held-out: 1", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_A}", out)
        self.assertIn("Part (a) whole: success@1 0.000", out)
        [row] = map(json.loads, self.artifact(SET_MODEL).read_bytes().splitlines())
        self.assertIsNone(row["grade"])
        self.assertEqual(row["unjudged"], "malformed answer")

        self.calls.clear()
        out, _ = self.score(line=line, save=True)
        self.assertEqual(len(self.calls), 1)
        self.assertIn("1 judge calls; 0 unjudged pairs", out)
        [row] = map(json.loads, self.artifact(SET_MODEL, version=2).read_bytes().splitlines())
        self.assertEqual((row["item"], row["grade"]), (EXTRA_A, 2))
        self.assertNotIn("unjudged", row)

    def test_content_filter_keeps_grade_zero_in_rank_and_is_not_asked_again(self):

        def reply(payload):
            content = "" if "Issue ACME-2 " in payload["messages"][1]["content"] else '{"score": 3}'
            return {"finish_reason": "content_filter", "message": {"content": content}}

        self.reply = reply
        path = self.directory / "held-run.gz"
        self.write_run(path, answer(self.held_id, EXTRA_B, ITEM))
        options = ["--run", f"held={path}"]
        line = answer("A003", EXTRA_A, ITEM)
        out, _ = self.score(*options, line=line, save=True)
        self.assertEqual(len(self.calls), 2)
        self.assertIn("2 refused pairs", out)
        self.assertIn("refused pairs, held-out: 1", out)
        self.assertIn(f"A003 {EXTRA_A}: finish_reason content_filter", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_B}", out)
        self.assertIn("success@1 0.000", out)
        self.assertIn("MRR@10 0.500", out)
        self.assertIn("nDCG@10 0.631", out)
        expected = {("A003", EXTRA_A), (self.held_id, EXTRA_B)}
        rows = list(map(json.loads, self.artifact(SET_MODEL).read_bytes().splitlines()))
        self.assertEqual({(row["query"], row["item"]) for row in rows}, expected)
        for row in rows:
            self.assertEqual(set(row), {"query", "item", "grade", "refused", "model", "prompt", "at"})
            self.assertIsNone(row["grade"])
            self.assertEqual(row["refused"], "finish_reason content_filter")
        self.calls.clear()
        out, _ = self.score(*options, line=line, save=True)
        self.assertEqual(self.calls, [])
        self.assertEqual(len(self.judgment_writes()), 1)
        self.assertIn("2 refused pairs", out)
        self.assertIn("MRR@10 0.500", out)

    def test_local_extra_grade_does_not_switch_default_judging_off(self):
        local = self.directory / "local.jsonl"
        local.write_bytes(json_lines({"query": "A001", "item": EXTRA_A, "grade": 1,
                                      "model": SET_MODEL, "prompt": JudgePrompt.parse(PROMPT).hash, "at": STAMP}))
        out, _ = self.score("--judgments", str(local), save=True)
        self.assertIn("1 judge calls; 0 unjudged pairs", out)
        self.assertEqual(len(self.calls), 1)
        self.assertIn("Issue ACME-3", self.calls[0]["messages"][1]["content"])
        [record] = map(json.loads, self.artifact(SET_MODEL).read_bytes().splitlines())
        self.assertEqual(record["item"], EXTRA_B)

    def local_score(self, *args, **kwargs):
        local_set = self.directory / "local-set.gz"
        local_set.write_bytes(self.set_bytes())
        local_sample = self.directory / "local-sample.jsonl"
        local_sample.write_bytes(json_lines(
            {"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": 1},
            {"pair": f"A002|{ITEM}", "model": OTHER_MODEL, "score": 3},
        ))
        return self.score("--set-file", str(local_set), "--sample", str(local_sample), "--no-judge", *args, **kwargs)

    def write_local_judgments(self, *rows):
        path = self.directory / "local-judgments.jsonl"
        prompt_hash = JudgePrompt.parse(PROMPT).hash
        path.write_bytes(json_lines(*({"query": "A001", "model": SET_MODEL, "prompt": prompt_hash, "at": STAMP,
                                      **row} for row in rows)))
        return str(path)

    def test_offline_score_refuses_judgments_for_another_prompt(self):
        path = self.write_local_judgments({"item": ITEM, "grade": 0, "prompt": "0123456789ab"})
        out, err = self.local_score("--judgments", path, expected=1, line=answer("A001", ITEM))
        self.assertEqual(out, "")
        self.assertIn(f"expected judge {SET_MODEL}@{JudgePrompt.parse(PROMPT).hash}", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_offline_local_judgments_cannot_override_pool_grades(self):
        for judgment in ({"grade": 0}, {"grade": None, "unjudged": "not available"}):
            with self.subTest(judgment=judgment):
                path = self.write_local_judgments({"item": ITEM, **judgment})
                out, _ = self.local_score("--judgments", path, line=answer("A001", ITEM))
                self.assertIn("Opened items graded 2 or 3: 3 of 4 graded", out)
                self.assertIn("0 unjudged pairs", out)

    def test_offline_null_judgment_requires_a_reason(self):
        path = self.write_local_judgments({"item": EXTRA_A, "grade": None})
        _, err = self.local_score("--judgments", path, expected=1, line=answer("A001", EXTRA_A, ITEM))
        self.assertIn("judgments line 1: invalid judgment", err)

    def test_offline_null_judgment_is_reported(self):
        path = self.write_local_judgments({"query": self.held_id, "item": EXTRA_A, "grade": None,
                                           "unjudged": "item unavailable"})
        out, _ = self.local_score("--judgments", path, line=answer(self.held_id, EXTRA_A, ITEM))
        self.assertIn("0 judge calls; 1 unjudged pairs", out)
        self.assertIn("unjudged pairs, held-out: 1", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_A}", out)
        self.assertIn("Part (a) whole: success@1 0.000", out)

    def test_offline_refusal_requires_one_string_reason_and_is_scored_as_zero(self):
        line = answer(self.held_id, EXTRA_A, ITEM)
        valid = {"query": self.held_id, "item": EXTRA_A, "grade": None, "refused": "finish_reason content_filter"}
        path = self.write_local_judgments(valid)
        out, _ = self.local_score("--judgments", path, line=line)
        self.assertIn("1 refused pairs", out)
        self.assertIn("refused pairs, held-out: 1", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_A}", out)
        held_report = next(row for row in out.splitlines() if row.startswith("Part (a) held-out:"))
        self.assertIn("MRR@10 0.500", held_report)
        out, _ = self.local_score("--judgments", path, line=answer(self.held_id, ITEM))
        self.assertIn("0 refused pairs", out)
        for overrides in ({"refused": 1}, {"unjudged": "malformed answer"}, {"grade": 2}):
            with self.subTest(overrides=overrides):
                path = self.write_local_judgments(valid | overrides)
                _, err = self.local_score("--judgments", path, expected=1, line=line)
                self.assertIn("judgments line 1: invalid judgment", err)
        self.assertEqual(self.calls, [])

    def test_local_set_can_use_another_judges_stored_grades(self):
        judge = Judge(OTHER_MODEL, JudgePrompt.parse(PROMPT))
        self.put(judge.filename, json_lines(*(
            {"query": query.id, "item": key, "grade": 1, "model": judge.model, "prompt": judge.prompt.hash, "at": STAMP}
            for query in read_set(self.set_bytes(), ISSUE).queries for key in query.pool
        )))
        out, _ = self.local_score("--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL, line=answer("A001", ITEM))
        self.assertIn(f"Judge {judge.id}: 0 judge calls; 0 unjudged pairs", out)
        self.assertIn("Opened items graded 2 or 3: 0 of 4 graded", out)
        self.assertEqual(self.calls, [])

    def test_no_judge_rejects_second_judges_family_in_stored_sample(self):
        _, err = self.score("--no-judge", models=("gemini-2", "openai/gpt-4"),
                            expected=1, line=answer("A001", ITEM))
        self.assertIn(f"second judge {OTHER_MODEL} shares the openai family", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_grades_rank_eleven_after_owner_exclusion(self):
        removed = f"issue:{REFERENCE_SET_ISSUE}"
        top = [f"issue:ACME-{index}" for index in range(1, 12)]
        self.put("set-v1.jsonl.gz", data(agent(pool=dict.fromkeys(top[:9], 0)), meta={**header(), "judge_model": SET_MODEL}))
        self.put("judge2-sample-v1.jsonl", json_lines({"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": 0}))
        self.score(line=answer("A001", removed, *top))
        self.assertEqual(len(self.calls), 1)
        self.assertIn("Issue ACME-10 ", self.calls[0]["messages"][1]["content"])

    def test_judging_uses_first_matched_document_block_across_score_groups(self):
        doc = f"/api/v1/artifacts/{DOC.split(':')[1]}"
        first = "First parcel block."
        filler = "x" * 2000
        last = "Later parcel block."
        self.routes.update({
            doc: {"name": "parcel.md", "project": "ACME"},
            doc + "/text": {"markdown": first + filler + last},
            doc + "/blocks": [{"id": "first", "from": 0, "to": len(first)},
                              {"id": "later", "from": len(first + filler), "to": len(first + filler + last)}],
        })
        line, other = answer("A001", DOC), answer("A001", DOC)
        line["results"][0]["block_id"] = "first"
        other["results"][0]["block_id"] = "later"
        other_path = self.directory / "other.gz"
        self.write_run(other_path, other)
        self.score("--run", f"other={other_path}", line=line)
        self.assertEqual(len(self.calls), 1)
        self.assertIn(first, self.calls[0]["messages"][1]["content"])
        self.assertNotIn(last, self.calls[0]["messages"][1]["content"])

    def test_retries_transient_http_without_printing_response_body(self):
        self.script.extend([(429, self.key), (200, '{"score": 3}')])
        with mock.patch.object(quality_judge.time, "sleep") as sleep:
            out, _ = self.score("--gateway-url", self.url, line=answer("A001", EXTRA_A))
        self.assertEqual(sleep.call_args_list, [mock.call(quality_judge._GATEWAY_WAITS[0])])
        self.assertIn("2 judge calls; 0 unjudged pairs", out)
        self.assertEqual(len(self.calls), 2)
        self.assertEqual(self.calls[0], self.calls[1])


class JudgmentReportTest(unittest.TestCase):
    def test_v3_report_attributes_each_tuning_failure_to_its_judge(self):
        query_set = read_set(data(sourced(agent("A003")), sourced(person("P003")), meta=header(3)), ISSUE)
        models = (SET_MODEL, "kimi-k3.1-pro")
        refused = {(model, "A003", ITEM): "synthetic private refusal" for model in models}
        refused[SET_MODEL, "P003", ITEM] = "synthetic held-out reason"
        unjudged = {(model, "A003", EXTRA_A): "synthetic private unjudged reason" for model in models}
        result = quality_judge.JudgingResult(f"{SET_MODEL}@6288ad93f06f", {}, 0, unjudged, refused,
                                             models[-1], quality_judge.kappa_text({}, {}))
        with redirect_stdout(output := io.StringIO()):
            result.report(query_set)
        report = output.getvalue()
        self.assertIn("refused pairs, tuning: 2", report)
        self.assertIn("refused pairs, held-out: 1", report)
        self.assertIn("unjudged pairs, tuning: 2", report)
        self.assertCountEqual([line.strip() for line in report.splitlines() if "tuning pair " in line], [
            f"refused tuning pair A003|{ITEM} ({model})" for model in models
        ] + [f"unjudged tuning pair A003|{EXTRA_A} ({model})" for model in models])
        self.assertNotIn("P003", report)
        self.assertNotIn("synthetic", report)


class KeptJudgmentsTest(unittest.TestCase):
    """score --no-save keeps its new grades in the cache and reads them back with the published ones."""

    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.judge = Judge(SET_MODEL, JudgePrompt.parse(PROMPT))

    def row(self, item, grade, **reason):
        return {"query": "A001", "item": item, "grade": grade, **reason, "model": self.judge.model,
                "prompt": self.judge.prompt.hash, "at": STAMP}

    def test_a_published_grade_wins_over_a_kept_one_unless_only_the_kept_row_answers(self):


        published = json_lines(self.row(EXTRA_A, 3), self.row(EXTRA_B, 2),
                               self.row(ITEM, None, unjudged="item unavailable"))
        (self.directory / self.judge.filename).write_bytes(json_lines(
            self.row(EXTRA_A, 1), self.row(EXTRA_B, None, unjudged="item unavailable"), self.row(ITEM, 0)))

        class Artifacts:
            def read_judgments(self, name):
                return published, "sha256:published"

        store = quality_judge.KeptJudgments(quality_judge.IssueJudgments(Artifacts()), self.directory)
        saved, token = store.read(self.judge)
        self.assertEqual({item: saved["A001", item] for item in (EXTRA_A, EXTRA_B, ITEM)},
                         {EXTRA_A: self.row(EXTRA_A, 3), EXTRA_B: self.row(EXTRA_B, 2), ITEM: self.row(ITEM, 0)})
        self.assertEqual(token, "sha256:published")

    def test_a_write_cut_off_part_way_leaves_the_previous_file_whole(self):

        path = self.directory / self.judge.filename
        quality_judge._write_judgments(path, {EXTRA_A: self.row(EXTRA_A, 3), EXTRA_B: self.row(EXTRA_B, 2)})
        before = path.read_bytes()
        with self.assertRaises(TypeError):
            quality_judge._write_judgments(path, {EXTRA_A: self.row(EXTRA_A, 1),
                                                  EXTRA_B: {**self.row(EXTRA_B, 0), "at": object()}})
        self.assertEqual(path.read_bytes(), before)
        self.assertEqual(list(self.directory.iterdir()), [path])


class JudgmentBoundaryTest(unittest.TestCase):
    def setUp(self):
        from unittest.mock import Mock, patch

        from quality_dispatch import ItemReads, SetArtifacts
        from quality_score_test import FixtureReads

        prompt = JudgePrompt.parse(PROMPT)
        self.primary = Judge(SET_MODEL, prompt)
        self.second = Judge("kimi-k3.1-pro", prompt)
        self.files = {}
        self.artifacts = Mock(spec=SetArtifacts, issue=ISSUE)
        self.artifacts.read_document.return_value = PROMPT
        self.artifacts.read_sample.return_value = None
        self.artifacts.read_judgments.side_effect = lambda name: self.files.get(name, (b"", None))
        self.items = ItemReads(FixtureReads({
            "/api/v1/issues/ACME-1": {"status": "todo", "title": "First parcel"},
            "/api/v1/issues/acme-3": {"status": "todo", "title": "Third parcel"},
        }), self.enterContext(tempfile.TemporaryDirectory()))

        def upload(issue, name, path, *, token, quiet):
            self.assertEqual((issue, name, quiet), (ISSUE, self.second.filename, True))
            self.assertEqual(token, self.files.get(name, (b"", None))[1])
            self.files[name] = path.read_bytes(), "sha256:uploaded"

        self.enterContext(patch("quality_judge._gateway_settings"))
        self.grade = self.enterContext(patch("quality_judge._gateway_grade", return_value=({"grade": 2}, 1)))
        self.upload = self.enterContext(patch("quality_judge.write_artifact", side_effect=upload))

    def _set(self, *rows):
        meta = header(3) | {"judge_prompt_hash": self.primary.prompt.hash}
        return read_set(data(*(sourced(row) for row in rows), meta=meta), ISSUE)

    def _saved_second(self, key, grade, **reason):
        row = {"query": "A003", "item": key, "grade": grade, **reason, "model": self.second.model,
               "prompt": self.second.prompt.hash, "at": STAMP}
        self.files[self.second.filename] = json_lines(row), "sha256:published"
        return row

    def _judge(self, query_set, *, offline=False):
        setup = quality_judge.check_judging(query_set, self.artifacts, models_under_test=(), blind_gate=True,
                                            second_judge=self.second.model, no_judge=offline, workers=1)
        setup = quality_judge.prepare_judgments(setup, b"")
        if offline:
            return quality_judge.read_known_grades(query_set, setup)
        candidates = {(query.id, key): None for query in query_set.queries for key in query.pool}
        return quality_judge.grade_runs(query_set, self.items, candidates, setup)

    def _selected_set(self):
        from quality_gate import gate_scoring_set

        original = self._set(agent("A001", pool={ITEM: 1}), agent("A003", pool={ITEM: 3}), person("P003"))
        self._saved_second(ITEM, 3)
        return gate_scoring_set(original, frozenset({"A001"}))

    def test_v3_excluded_numeric_sample_is_not_redrawn_offline_or_active(self):
        selected = self._selected_set()
        self.artifacts.read_sample.return_value = json_lines(
            {"pair": f"A001|{ITEM}", "model": self.second.model, "score": 1})
        for offline in (True, False):
            with self.subTest(offline=offline):
                self.artifacts.read_judgments.reset_mock()
                result = self._judge(selected, offline=offline)
                self.assertEqual(result.grades, {("A003", ITEM): 3, ("P003", ITEM): 2})
                reads = [call.args[0] for call in self.artifacts.read_judgments.call_args_list]
                self.assertEqual((result.agreement, result.agreement_pairs, reads, result.calls, self.grade.call_count),
                                 ("linear weighted kappa n/a over 0 pairs", frozenset(), [self.primary.filename], 0, 0))
                self.upload.assert_not_called()

    def test_v3_numeric_sample_keeps_only_surviving_pairs_offline_and_active(self):
        selected = self._selected_set()
        self.artifacts.read_sample.return_value = json_lines(
            {"pair": f"A001|{ITEM}", "model": self.second.model, "score": 1},
            {"pair": f"P003|{ITEM}", "model": self.second.model, "score": 0})
        for offline in (True, False):
            with self.subTest(offline=offline):
                self.artifacts.read_judgments.reset_mock()
                result = self._judge(selected, offline=offline)
                self.assertIn("over 1 pairs", result.agreement)
                if offline:
                    self.assertEqual(result.agreement_pairs, {("P003", ITEM)})
                self.artifacts.read_judgments.assert_called_once_with(self.primary.filename)
                self.grade.assert_not_called()
                self.upload.assert_not_called()

    def test_v3_absent_sample_uses_saved_second_grades_and_fills_only_missing_pairs(self):
        selected = self._selected_set()
        known = self._judge(selected, offline=True)
        self.assertEqual(known.agreement_pairs, {("A003", ITEM), ("P003", ITEM)})
        self.assertIn("over 1 pairs", known.agreement)
        self.grade.assert_not_called()
        self.upload.assert_not_called()
        active = self._judge(selected)
        self.assertEqual(active.agreement, "linear weighted kappa 1.000 over 2 pairs")
        self.grade.assert_called_once()
        self.assertEqual(self.grade.call_args.args[0], self.second)
        self.upload.assert_called_once()

    def test_v3_append_preserves_lowercase_second_refusal_and_reports_canonical_key(self):
        key, reason = "issue:acme-3", "synthetic private refusal"
        query_set = self._set(agent("A003", pool={key: 1, ITEM: 3}))
        saved = self._saved_second(key, None, refused=reason)
        result = self._judge(query_set)
        self.upload.assert_called_once()
        rows = list(map(json.loads, self.files[self.second.filename][0].splitlines()))
        self.assertIn(saved, rows)
        self.assertCountEqual([(row["item"], row["grade"]) for row in rows], [(key, None), (ITEM, 2)])
        self.assertEqual(result.refused, {(self.second.model, "A003", key): reason})
        with redirect_stdout(output := io.StringIO()):
            result.report(query_set, structured_tuning=True)
        report = output.getvalue()
        self.assertIn(f"refused tuning pair A003|issue:ACME-3 ({self.second.model})", report)
        prefix = "Tuning judgment: "
        self.assertEqual([json.loads(line.removeprefix(prefix)) for line in report.splitlines()
                          if line.startswith(prefix)], [
            {"result": "refused", "judge": self.second.model, "query_id": "A003", "item_key": "issue:ACME-3"},
        ])
        self.assertNotIn(reason, report)
        self.assertNotIn(key, report)

    def test_v3_new_lowercase_second_grade_reuses_the_original_lookup_key(self):
        key = "issue:acme-3"
        query_set = self._set(agent("A003", pool={key: 1}))
        first = self._judge(query_set)
        self.assertEqual(first.calls, 1)
        self.assertIn("Issue acme-3 ", self.grade.call_args.args[1])
        [row] = map(json.loads, self.files[self.second.filename][0].splitlines())
        self.assertEqual((row["query"], row["item"], row["grade"]), ("A003", key, 2))
        replay = self._judge(query_set)
        self.assertEqual(replay.calls, 0)
        self.assertIn("over 1 pairs", replay.agreement)
        self.grade.assert_called_once()
        self.upload.assert_called_once()

    def test_v3_append_still_rejects_non_item_text_in_saved_judgments(self):
        self._saved_second("issue:acme-3 private text", 1)
        with self.assertRaises(quality_judge.OutputRefused):
            self._judge(self._set(agent("A003", pool={ITEM: 3})))
        self.upload.assert_not_called()


if __name__ == "__main__":
    unittest.main()
