#!/usr/bin/env python3
import argparse
from collections import defaultdict
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import traceback
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET


ROOT = ".github/scratch/infra8857/wrapper-fixture"
PREFIX = "//" + ROOT
SUPPORT = {
    PREFIX + "/go:go_wrapped": ("GO", "TestWrappedGoContract"),
    PREFIX + "/go:go_linux": ("GO", "TestWrappedGoContract"),
    PREFIX + "/bun:bun_native": ("BUN", "wrapped Bun contract"),
    PREFIX + "/shell:shell_wrapped": ("SHELL", None),
}
DESIRED = {
    PREFIX + "/bun-tools:bun_wrapped": ("BUN", "wrapped Bun contract"),
    PREFIX + "/explicit-data:shell_data": ("SHELL", None),
}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def label(value):
    return value.lstrip("@") if value.startswith("@") and "//" == value.lstrip("@")[:2] else value


def values(rule, name):
    attr = rule.find(f"./*[@name='{name}']")
    return [] if attr is None else [label(item.attrib["value"]) for item in attr if "value" in item.attrib]


def linux(rule):
    constraints = values(rule, "target_compatible_with")
    return len(constraints) == 1 and bool(re.fullmatch(r"@{1,2}platforms(?:[+~][^/]*)?//os:linux", constraints[0]))


class Driver:
    def __init__(self, args):
        self.mode = args.mode
        self.workspace = Path(__file__).resolve().parents[4]
        self.out = Path(args.out).resolve()
        self.out.mkdir(parents=True, exist_ok=False)
        self.temp = Path(tempfile.mkdtemp(prefix="wrapper-fixture-", dir=os.environ["TMPDIR"]))
        self.bazel = [args.bazel, f"--output_user_root={self.temp / 'bazel'}", "--host_jvm_args=-Xmx1536m"]
        self.common = ["--color=no", "--curses=no", f"--repository_cache={self.temp / 'repository-cache'}"]
        self.summary = {"mode": self.mode, "workspace": str(self.workspace), "scratch_runtime": str(self.temp), "commands": [], "controls": {}, "reports": []}
        self.env = dict(os.environ, FIXTURE_INHERITED="inherited environment value")
        poison = self.temp / "poison"
        poison.mkdir()
        for tool in ("go", "bun", "psql"):
            path = poison / tool
            path.write_text(f"#!/bin/sh\nprintf 'POISONED_HOST_{tool}\\n' >&2\nexit 97\n")
            path.chmod(0o755)
        self.poison = poison

    def run(self, name, arguments, env=None):
        command = self.bazel + arguments[:1] + self.common + arguments[1:]
        started = time.monotonic()
        with (self.out / f"{name}.stdout").open("wb") as stdout, (self.out / f"{name}.stderr").open("wb") as stderr:
            result = subprocess.run(command, cwd=self.workspace, env=env or self.env, stdout=stdout, stderr=stderr)
        self.summary["commands"].append({"name": name, "argv": command, "command": shlex.join(command), "exit_code": result.returncode, "seconds": round(time.monotonic() - started, 3)})
        print(f"{name}: exit {result.returncode}", flush=True)
        return result.returncode

    def query(self, package, expected_failure=None):
        name = "query-" + package
        code = self.run(name, ["query", "--output=xml", PREFIX + "/" + package + ":*"])
        text = (self.out / f"{name}.stderr").read_text()
        if expected_failure is not None:
            require(code != 0, f"{package}: missing behavior unexpectedly accepted at baseline")
            require(re.search(expected_failure, text), f"{package}: unexpected failure; inspect {name}.stderr")
            require(f"{ROOT}/{package}/BUILD.bazel" in text, f"{package}: diagnostic is not bound to fixture BUILD.bazel")
            diagnostics = [line for line in text.splitlines() if line.startswith("ERROR:") or line.startswith("Error in ")]
            for diagnostic in diagnostics:
                allowed = (
                    re.search(expected_failure, diagnostic)
                    or diagnostic == "ERROR: Traceback (most recent call last):"
                    or ("Evaluation of query" in diagnostic and "failed" in diagnostic)
                    or ("no such target" in diagnostic and PREFIX + "/" + package + ":" in diagnostic)
                    or ("package contains errors" in diagnostic and ROOT + "/" + package in diagnostic)
                )
                require(allowed, f"{package}: extra unexpected diagnostic: {diagnostic}")
            self.summary["controls"][package] = {"outcome": "EXPECTED_BASELINE_FAILURE", "diagnostics": diagnostics}
            return {}
        require(code == 0, f"{package}: query failed; inspect {name}.stderr")
        parsed = ET.parse(self.out / f"{name}.stdout")
        return {label(rule.attrib["name"]): rule for rule in parsed.findall("./rule")}

    def inspect_attributes(self, rules):
        for target in SUPPORT | (DESIRED if self.mode == "after" else {}):
            require(target in rules, f"missing queried public target {target}")
            public = rules[target]
            require(public.attrib["class"] == "sh_test", f"{target}: public wrapper is not sh_test")
            tags = values(public, "tags")
            require("fixture-public" in tags and "manual" not in tags, f"{target}: public tags lost")
            if "/go:" in target or "/bun:" in target or "/bun-tools:" in target:
                require("cpu:4" in tags, f"{target}: cpu:4 tag lost")
            if "/shell:" in target:
                require("exclusive" in tags, f"{target}: exclusive tag lost")
            if "/explicit-data:" in target:
                require({"no-sandbox", "external"}.issubset(tags), f"{target}: shell tags lost")
            if target.endswith(":go_wrapped"):
                require(values(public, "target_compatible_with") == [], "unconstrained Go wrapper gained a constraint")
            elif target.endswith(":go_linux"):
                inner = rules[target + "_inner"]
                require(linux(inner), "Go inner Linux constraint missing")
                if self.mode == "baseline":
                    require(values(public, "target_compatible_with") == [], "baseline Go constraint control did not reproduce exactly")
                    self.summary["controls"]["go-linux"] = {"outcome": "EXPECTED_BASELINE_FAILURE", "public_constraints": [], "inner_constraints": values(inner, "target_compatible_with")}
                else:
                    require(linux(public), "Go public Linux constraint was not copied")
            else:
                require(linux(public), f"{target}: Linux compatibility lost")
            data = values(public, "data")
            if "/go:" in target:
                inner = rules[target + "_inner"]
                require(values(inner, "tags") == ["manual"], f"{target}: inner tags are not manual alone")
                require(target + "_inner" in data, f"{target}: inner missing from public data")
                require(PREFIX + "/go:testdata/message.txt" in values(inner, "data"), f"{target}: declared Go data lost")
            elif "/bun" in target:
                package = "bun-tools" if "/bun-tools:" in target else "bun"
                require(PREFIX + "/" + package + ":message.txt" in data, f"{target}: declared Bun data lost")
                require(PREFIX + ":contract.test.ts" in data, f"{target}: Bun source missing from public data")
            elif "/shell:" in target:
                require(PREFIX + "/shell:payload" in data, f"{target}: wrapped shell executable lost")
            else:
                require({PREFIX + "/explicit-data:message.txt", PREFIX + ":shell-contract.sh", "//:bazel_pins", "//bazel/sh:checkout.sh"}.issubset(data), f"{target}: explicit data merge lost inputs")

    def test(self, name, patterns, expected, wrong=False):
        env = dict(self.env)
        if wrong:
            env["FIXTURE_INHERITED"] = "wrong input value"
        bep = self.out / f"{name}.bep.json"
        code = self.run(name, [
            "test", "--config=ci", "--keep_going", "--jobs=2", "--local_test_jobs=1",
            f"--disk_cache={self.temp / 'disk-cache'}",
            "--local_resources=cpu=2", "--local_resources=memory=2048", "--nocache_test_results",
            "--runs_per_test=1", "--flaky_test_attempts=1", "--test_output=errors",
            f"--build_event_json_file={bep}", "--build_event_publish_all_actions",
            f"--test_env=PATH={self.poison}:{self.env['PATH']}", f"--test_env=FIXTURE_POISON_DIR={self.poison}",
            f"--test_env=GOROOT={self.poison / 'wrong-host-goroot'}",
            *patterns,
        ], env)
        expected_code = 3 if wrong else 0
        require(bep.is_file(), f"{name}: BEP missing")
        results = defaultdict(list)
        summaries = defaultdict(list)
        finished = []
        for line in bep.read_text().splitlines():
            event = json.loads(line)
            if "testResult" in event:
                target = label(event["id"]["testResult"]["label"])
                results[target].append(event["testResult"])
            if "testSummary" in event:
                target = label(event["id"]["testSummary"]["label"])
                summaries[target].append(event["testSummary"])
            if "finished" in event:
                finished.append(event["finished"])
        for target, attempts in results.items():
            require(target.startswith(PREFIX + "/"), f"{name}: unrelated test executed: {target}")
            for index, result in enumerate(attempts, 1):
                destination = self.out / name / target[len(PREFIX) + 1:].replace(":", "/")
                if len(attempts) != 1:
                    destination /= f"attempt-{index}"
                destination.mkdir(parents=True)
                for item in result.get("testActionOutput", []):
                    filename = item["name"]
                    if filename not in ("test.log", "test.xml"):
                        continue
                    uri = urlparse(item.get("uri", ""))
                    require(uri.scheme == "file" and uri.netloc in ("", "localhost"), f"{target}: nonlocal report URI")
                    source = Path(unquote(uri.path))
                    require("/testlogs/" + target[2:].replace(":", "/") + "/" in str(source), f"{target}: output bound to another test action: {source}")
                    shutil.copyfile(source, destination / filename)
                    self.summary["reports"].append({"label": target, "phase": name, "name": filename, "uri": item["uri"], "path": str((destination / filename).relative_to(self.out)), "sha256": hashlib.sha256((destination / filename).read_bytes()).hexdigest()})
        require(code == expected_code, f"{name}: exit {code}, expected {expected_code}; inspect {name}.stderr")
        require(len(finished) == 1, f"{name}: no unique terminal build event")
        require(finished[0].get("exitCode", {}).get("code", 0) == expected_code, f"{name}: terminal BEP exit disagrees")
        require(set(results) == set(expected), f"{name}: wrong executed test set: {sorted(results)}")
        require(set(summaries) == set(expected), f"{name}: wrong summary test set: {sorted(summaries)}")
        status = "FAILED" if wrong else "PASSED"
        for target, (kind, case_name) in expected.items():
            require(len(results[target]) == 1 and len(summaries[target]) == 1, f"{target}: repeated run/attempt/shard")
            result = results[target][0]
            summary = summaries[target][0]
            require(result.get("status") == status and summary.get("overallStatus") == status, f"{target}: wrong native status")
            require(summary.get("totalRunCount") == 1 and not summary.get("totalNumCached", 0) and not result.get("cachedLocally", False), f"{target}: not one fresh execution")
            destination = self.out / name / target[len(PREFIX) + 1:].replace(":", "/")
            require(all((destination / filename).is_file() for filename in ("test.log", "test.xml")), f"{target}: missing own native outputs")
            log = (destination / "test.log").read_text(errors="replace")
            require("POISONED_HOST_" not in log, f"{target}: host poison executed")
            if wrong:
                require("wrong input value" in log, f"{target}: wrong input did not cause the failure")
                require(f"WRAPPER_FIXTURE_{kind}_OK" not in log, f"{target}: success marker in failed test")
            else:
                matches = re.findall(rf"WRAPPER_FIXTURE_{kind}_OK label=(\S+)", log)
                require(len(matches) == 1 and label(matches[0]) == target, f"{target}: log not bound once to public label")
            xml = ET.parse(destination / "test.xml")
            cases = list(xml.iter("testcase"))
            failures = list(xml.iter("failure")) + list(xml.iter("error"))
            require(bool(failures) == wrong, f"{target}: XML verdict disagrees with BEP")
            if case_name is not None:
                require(len(cases) == 1 and cases[0].get("name") == case_name, f"{target}: XML is not the native {kind} testcase")
                require(not list(xml.iter("skipped")), f"{target}: native case skipped")
            print(f"{name}: {target}: {status}; own test.log/test.xml retained", flush=True)

    def execute(self):
        rules = {}
        for package in ("go", "bun", "shell"):
            rules.update(self.query(package))
        patterns = [PREFIX + "/" + package + "/..." for package in ("go", "bun", "shell")]
        if self.mode == "after":
            for package in ("bun-tools", "explicit-data"):
                rules.update(self.query(package))
            patterns = [PREFIX + "/..."]
        self.inspect_attributes(rules)
        expected = SUPPORT | (DESIRED if self.mode == "after" else {})
        self.test("positive", patterns, expected)
        bun_target = PREFIX + ("/bun-tools:bun_wrapped" if self.mode == "after" else "/bun:bun_native")
        contracts = SUPPORT | DESIRED
        wrong_targets = {target: contracts[target] for target in (PREFIX + "/go:go_wrapped", bun_target)}
        self.test("wrong-input", list(wrong_targets), wrong_targets, wrong=True)
        if self.mode == "baseline":
            self.query("explicit-data", r"multiple values for keyword argument ['\"]data['\"]")
            self.query("bun-tools", r"no such attribute ['\"]tools['\"] in ['\"]sh_test['\"] rule")
        self.summary["outcome"] = "EXPECTED_BASELINE" if self.mode == "baseline" else "PASS"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--mode", required=True, choices=("baseline", "after"))
    parser.add_argument("--out", required=True)
    parser.add_argument("--bazel", default="bazel")
    args = parser.parse_args()
    require(os.environ.get("CI") == "true", "run only in the approved CI job")
    require(os.environ.get("TMPDIR") and Path(os.environ["TMPDIR"]).is_dir(), "set TMPDIR to the CI runner's scratch directory")
    driver = Driver(args)
    code = 0
    try:
        driver.execute()
    except Exception as error:
        code = 1
        driver.summary["outcome"] = "UNEXPECTED_FAILURE"
        driver.summary["error"] = str(error)
        (driver.out / "driver-traceback.txt").write_text(traceback.format_exc())
        print(str(error), file=sys.stderr)
    finally:
        shutdown = subprocess.run(driver.bazel + ["shutdown"], cwd=driver.workspace, env=driver.env, capture_output=True)
        (driver.out / "shutdown.stdout").write_bytes(shutdown.stdout)
        (driver.out / "shutdown.stderr").write_bytes(shutdown.stderr)
        driver.summary["shutdown_exit_code"] = shutdown.returncode
        if shutdown.returncode != 0:
            code = 1
            driver.summary["outcome"] = "UNEXPECTED_FAILURE"
        (driver.out / "summary.json").write_text(json.dumps(driver.summary, indent=2) + "\n")
    print(json.dumps({"outcome": driver.summary["outcome"], "summary": str(driver.out / "summary.json")}))
    return code


if __name__ == "__main__":
    sys.exit(main())
