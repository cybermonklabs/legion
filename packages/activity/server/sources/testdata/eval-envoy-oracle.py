"""Write or check eval-envoy-corpus.json, the table of omp `eval` cells that eval-envoy.test.ts reads.

Usage, from packages/activity:
  uv run --no-project --python 3.13 python -I server/sources/testdata/eval-envoy-oracle.py write
  uv run --no-project --python 3.13 python -I server/sources/testdata/eval-envoy-oracle.py check

Each row is one cell. `expect` is the answer of the grammar in eval-envoy.ts, declared by hand,
never taken from the reader: `TESTS` holds cells for each rule and edge of the reader,
`COVERAGE_ROWS` one named cell per accepted form, `DIAGNOSIS` controls and cells that look like a
call that does not run, `POPULATION_SHAPES` made-up cells with the shapes of the store's eval cells
that name an Envoy call, and `REVIEW` and `REVIEW_PROBES` cells written to probe the grammar's
rules; a row with `limit` is a stated limit, whose declared answer is false. A mutant is a control
cell (`CONTROLS`) under a wrapper (`WRAPPERS`), which declares the answer for a call control, for
a read control and, where it differs, for a named control ("call": the control's own answer).
`runs` and `tokens` come from CPython. For a Python cell that holds no `%` and no `!` (omp runs
such a cell unchanged), `runs[v]` is what a fresh
`python -I` child of that minor version observed: the child installs a fresh module as
`__main__`, runs a prelude shaped like omp's (`tool` is a proxy whose calls reach the global
`_bridge_call`) and then the cell with omp's compile steps (the rewrite of a one-argument
`tool.read(x)` into `__omp_with_call_site__`, the split of a last expression, top-level await),
and records each tool call at `_bridge_call`. `ran` is the Envoy call those records make (a
subscribe or unsubscribe, or a `write` to `xd://envoy_subscribe` or `xd://envoy_unsubscribe`),
`bridge` every tool name, and `raised` the exception class or null. Any other cell is not run:
its `runs[v]` is null. `tokens[v]` are the string and comment spans of CPython's `tokenize`, an
f-string from its start token to its end token, or null when `tokenize` raises.

`write` regenerates the rows, computes the running version's `runs` and `tokens`, keeps the other
versions' fields of a row whose text is unchanged, refuses to write when a declared answer is
false against a run (a stated-limit row must be false), and formats the file with Biome. Run it
under CPython 3.11, 3.12, 3.13 and 3.14. `check` first compares the file's rows with the declared
rows; when they differ, it prints each difference and exits 1 before any cell runs. Then it
observes a positive control cell and a planted fault (an answer that drops the order rule must be
found false), runs the declared cells, and compares the running version's fields with the file.
It prints one line per difference and the counters, and exits 1 on a difference, 2 when the
control or the planted fault fails, and 3 when a counter is 0.
"""

import concurrent.futures
import io
import json
import pathlib
import re
import subprocess
import sys
import tokenize
import warnings

HERE = pathlib.Path(__file__).resolve().parent
CORPUS = HERE / "eval-envoy-corpus.json"
VERSIONS = ["3.11", "3.12", "3.13", "3.14"]
VERSION = f"{sys.version_info[0]}.{sys.version_info[1]}"
NAME = re.compile(r"envoy_(?:un)?subscribe")
ADDRESSES = {"xd://envoy_subscribe": "subscribe", "xd://envoy_unsubscribe": "unsubscribe"}
RULES = [
    "not-python",
    "gate-character",
    "gate-percent-bang",
    "gate-backslash",
    "string",
    "brackets",
    "bridge-tool",
    "bridge-underscore",
    "bridge-string",
    "bridge-tool-list",
    "name",
    "order",
    "mixed",
]
REFUSED_AT_STEPS_1_TO_3 = set(RULES[:6])


def sub(*topics):
    return {"call": {"op": "subscribe", "topics": list(topics)}}


def unsub(*topics):
    return {"call": {"op": "unsubscribe", "topics": list(topics) if topics else None}}


NULL = {"call": None}


PY = "await tool.envoy_subscribe({'topics': ['a.b']})"
JS = "await tool.envoy_subscribe({ topics: ['a.b'] });"
TOPIC = "dispatch.issue.EXA.EXA-1.>"
CONTROL = PY
FAULT = "if False: pass; " + PY

TESTS = [
    ("test-string-1", "py", "print(\"await tool.envoy_subscribe({'topics': ['" + TOPIC + "']})\")", "bridge-string"),
    ("test-string-2", "py", "# await tool.envoy_subscribe({'topics': ['" + TOPIC + "']})\nprint(1)", NULL),
    ("test-string-3", "py", '"""\nawait tool.envoy_subscribe({\'topics\': [\'' + TOPIC + "']})\n\"\"\"\nprint(1)", "bridge-string"),
    ("test-string-4", "py", "x = '''envoy_unsubscribe()'''", "name"),
    ("test-string-5", "py", 's = """\\""" envoy_unsubscribe()"""', "gate-backslash"),
    ("test-string-6", "py", "s = '''\\''' envoy_unsubscribe()'''", "gate-backslash"),
    ("test-string-7", "py", "s = '''a \\''' await tool.envoy_subscribe({'topics': ['" + TOPIC + "']}) '''\nprint(s)", "gate-backslash"),
    ("test-string-8", "py", '""" envoy_unsubscribe() """', "name"),
    ("test-string-9", "py", "# envoy_unsubscribe({})\nawait tool.envoy_subscribe({'topics': ['a.#']})", sub("a.#")),
    ("test-string-10", "py", PY + "  # envoy_unsubscribe()", sub("a.b")),
    ("test-string-11", "py", "await tool.envoy_unsubscribe({})", unsub()),
    ("test-language-1", "js", JS, "not-python"),
    ("test-language-2", "js", 'const s: string = "x";\nconst x: any = 1;\nconst y = x!/\'/; ' + JS + " //'/1;", "not-python"),
    ("test-language-3", "js", 'const s: string = "x";\nconst f = (v: any) => v;\nconst y = f<string>/\'/; ' + JS + " //'/1;", "not-python"),
    ("test-language-4", "js", "try { await tool.envoy_subscribe`tag`({ topics: ['a.b'] }); } catch {}", "not-python"),
    ("test-language-5", "js", "function envoy_unsubscribe() { return 1; }", "not-python"),
    ("test-language-6", "js", "class H { #envoy_unsubscribe() {} run() { return this.#envoy_unsubscribe(); } }\nnew H().run();", "not-python"),
    ("test-language-7", "js", "interface Helpers { envoy_unsubscribe(): void }\nconsole.log(1);", "not-python"),
    ("test-language-8", "js", "// envoy_unsubscribe\nconst s = `${await tool.\\u0065nvoy_unsubscribe({})}`;", "not-python"),
    ("test-language-9", "js", "const s20: string = 'q';\ndeclare const q20: unknown, r20 = await tool.envoy_subscribe({ topics: ['d2'] });", "not-python"),
    ("test-language-10", "js", "// envoy_subscribe\nconst x = 1 / 2; await tool.\\u0065nvoy_unsubscribe({});", "not-python"),
    ("test-language-11", "js", "// " + JS + "\nconsole.log(1);", "not-python"),
    ("test-language-12", "js", "console.log(`envoy_unsubscribe({})`);", "not-python"),
    ("test-language-13", "js", 'await tool["write"]({ path: "xd://envoy_subscribe", content: { topics: ["a.b"] } });', "not-python"),
    ("test-language-14", None, PY, "not-python"),
    ("test-language-15", "javascript", JS, "not-python"),
    ("test-language-16", "js", "console.log('hi');", NULL),
    ("test-language-17", "js", "await tool.write({ path: 'notes.md', content: 'x' });", NULL),
    ("test-language-18", None, "print('hi')", NULL),
    ("test-line-1", "py", "a = 1  # note\n" + PY, "order"),
    ("test-line-2", "py", "a = 1  # " + PY + "\nprint(a)", NULL),
    ("test-line-3", "py", "a = 1  # note\r\n" + PY, "gate-character"),
    ("test-line-4", "py", "a = 1  # " + PY + "\r\nprint(a)", "gate-character"),
    ("test-line-5", "py", "a = 1  # note\r" + PY, "gate-character"),
    ("test-line-6", "py", "a = 1  # " + PY + "\rprint(a)", "gate-character"),
    ("test-line-7", "py", "a = 1  # note\u2028" + PY, "gate-character"),
    ("test-line-8", "py", "a = 1  # " + PY + "\u2028print(a)", "gate-character"),
    ("test-line-9", "py", "a = 1  # note\u2029" + PY, "gate-character"),
    ("test-line-10", "py", "a = 1  # " + PY + "\u2029print(a)", "gate-character"),
    ("test-line-11", "py", "await tool.envoy_subscribe\n({'topics': ['a.b']})", "bridge-tool"),
    ("test-line-12", "py", "await tool.envoy_subscribe\r({'topics': ['a.b']})", "gate-character"),
    ("test-line-13", "py", "await tool.write\r({'path': 'xd://envoy_unsubscribe', 'content': {}})", "gate-character"),
    ("test-line-14", "py", "s = 'a\rb'; " + PY, "gate-character"),
    ("test-line-15", "py", "await tool.envoy_subscribe \t({'topics': ['a.b']})", "bridge-tool"),
    ("test-address-1", "py", "to = 'xd://envoy_unsubscribe'\nawait tool.write\n({'path': to, 'content': {}})", "bridge-tool"),
    ("test-address-2", "py", "w = tool.write\nawait w({'path': 'xd://envoy_subscribe', 'content': {'topics': ['a.b']}})", "bridge-tool"),
    ("test-address-3", "py", "await getattr(tool, 'write')({'path': 'xd://envoy_subscribe', 'content': {'topics': ['a.b']}})", "bridge-tool"),
    ("test-address-4", "py", "print(await tool.read({'path': 'xd://envoy_subscribe'}))", NULL),
    ("test-address-5", "py", "print('xd://envoy_unsubscribe')", "name"),
    ("test-address-6", "py", "await tool.write\n({'path': 'notes.md', 'content': 'x'})", NULL),
    ("test-address-7", "py", "await tool.write({'path': 'xd://envoy_publish', 'content': {'topics': ['a.b']}})", NULL),
    ("test-gate-1", "py", "await \u00e9envoy_subscribe({'topics': ['a.b']})", "gate-character"),
    ("test-gate-2", "py", "s = 'a\u2028b'\n" + PY, "gate-character"),
    ("test-gate-3", "py", "a = 1  # done!\u2028" + PY, "gate-character"),
    ("test-gate-4", "py", "x = 1 != 2\n# c\f" + PY, "gate-character"),
    ("test-gate-5", "py", "a = 1  # 5%\v" + PY, "gate-character"),
    ("test-gate-6", "py", "s = 'abc\\\r\ndef'\n" + PY, "gate-character"),
    ("test-gate-7", "py", "s = 'a\\\rb'\n" + PY, "gate-character"),
    ("test-gate-8", "py", "!echo " + PY, "gate-percent-bang"),
    ("test-gate-9", "py", "%%bash\necho " + PY, "gate-percent-bang"),
    ("test-gate-10", "py", "x = 1\n  %time " + PY, "gate-percent-bang"),
    ("test-gate-11", "py", "out = !echo " + PY, "gate-percent-bang"),
    ("test-gate-12", "py", "x = !echo '''\n" + PY + "\nz = 1  # '''", "gate-percent-bang"),
    ("test-gate-13", "py", "out = !echo envoy_unsubscribe({})", "gate-percent-bang"),
    ("test-gate-14", "py", "t = %env envoy_unsubscribe({})", "gate-percent-bang"),
    ("test-gate-15", "py", "if True:\n    r = !echo envoy_unsubscribe({})\nprint(r)", "gate-percent-bang"),
    ("test-gate-16", "py", "a, b = !echo envoy_unsubscribe({})", "gate-percent-bang"),
    ("test-gate-17", "py", "x = 1 != 2\n" + PY, "gate-percent-bang"),
    ("test-gate-18", "py", "s = '%s' % x\n" + PY, "gate-percent-bang"),
    ("test-gate-19", "py", "x = 1 != 2  # " + PY, "gate-percent-bang"),
    ("test-gate-20", "py", PY, sub("a.b")),
    ("test-gate-21", "py", "s = 'a\\nb'\nx = 1 > 2 and 5 - 2\nif x:\n\t" + PY, "gate-backslash"),
    ("test-gate-22", "py", "# " + PY, NULL),
    ("test-gate-23", "py", "s = '\u00e9'\nprint(s)", NULL),
    ("test-edge-1", "py", "await my_envoy_subscribe({'topics': ['a.b']})", "name"),
    ("test-edge-2", "py", "do_envoy_subscribe(5)", "name"),
    ("test-edge-3", "py", 's = """abc\n' + PY, "string"),
    ("test-edge-4", "py", 'print(f"\\{' + PY + '}")', "gate-backslash"),
    ("test-edge-5", "py", 'print(f"{v} envoy_unsubscribe()")', "name"),
    ("test-edge-6", "py", "await tool.envoy_subscribe({'topics': ['a.)b']})", sub("a.)b")),
    ("test-call-name-1", "py", "def envoy_unsubscribe():\n    print('x')", "name"),
    ("test-call-name-2", "py", "def envoy_unsubscribe():\n    return 'local'", "name"),
    ("test-call-name-3", "py", "def envoy_unsubscribe():\n    return 'local'\nprint(envoy_unsubscribe())", "name"),
    ("test-call-name-4", "py", "async def envoy_subscribe(topics=[]): ...", "name"),
    ("test-call-name-5", "py", "await envoy_subscribe({'topics': ['a.b']})", "name"),
    ("test-call-name-6", "py", "await tool . envoy_subscribe({'topics': ['a.b']})", "bridge-tool"),
    ("test-call-name-7", "py", "(tool.envoy_subscribe  # c\n ({'topics': ['a.b']}))", "bridge-tool"),
    ("test-call-name-8", "py", "t.envoy_subscribe \t({'topics': ['a.b']})", "name"),
    ("test-fstring-1", "py", 'print(f"{await tool.envoy_subscribe({\'topics\': [\'' + TOPIC + '\']})}")', "string"),
    ("test-fstring-2", "py", "print(rf'''x {await tool.envoy_unsubscribe({})}''')", "bridge-string"),
    ("test-fstring-3", "py", 'print(t"{await tool.envoy_subscribe({\'topics\': [\'' + TOPIC + '\']})}")', "string"),
    ("test-fstring-4", "py", "await tool.write({'path': 'xd://envoy_subscribe', 'content': {'topics': ['" + TOPIC + "']}})", "bridge-tool-list"),
    ("test-fstring-5", "py", 'print(f"envoy_subscribe {x}")', "name"),
    ("test-fstring-6", "py", 'print(f"{{envoy_subscribe({x})}}")', "name"),
    ("test-fstring-7", "py", 'print(f"{n}"); ' + PY, "order"),
    ("test-interpolation-1", "py", 'print(f"{\'\\\'}\' + str(await tool.envoy_subscribe({\'topics\':[\'x.>\']}))}")', "gate-backslash"),
    ("test-interpolation-2", "py", "s = tool.envoy_subscribe\nawait s({'topics': ['x.>']})", "bridge-tool"),
    ("test-interpolation-3", "py", "fns = {'u': tool.envoy_unsubscribe}\nawait fns['u']({})", "bridge-tool"),
    ("test-interpolation-4", "py", 'print(f"{name:\'>10}")\n' + PY, "string"),
    ("test-interpolation-5", "py", 'x = f"{"a" + "b"}"\n' + PY, "string"),
    ("test-interpolation-6", "py", 'x = f"""{\n  1 # } "\n}"""\n' + PY, "string"),
    ("test-interpolation-7", "py", 'print(f"{f\'{1}\'}" + str(' + PY + "))", "string"),
    ("test-interpolation-8", "py", 'print(f"{x:{w}}"); ' + PY, "order"),
    ("test-literal-1", "py", "print((await tool.envoy_subscribe({'topics':['dispatch.issue.EXA.EXA-1008.>']}))['text'])", sub("dispatch.issue.EXA.EXA-1008.>")),
    ("test-literal-2", "py", "print((await tool.envoy_subscribe(dict(topics=coordTopics)))['text'])", "name"),
    ("test-literal-3", "py", "print(await tool.read({'path':'xd://envoy_subscribe'}))", NULL),
    ("test-topics-1", "py", "print('github.acme.exp-a.pr.62.>')\nawait tool.envoy_subscribe({'topics': mine})", "name"),
    ("test-topics-2", "py", "t = 'github.acme.exp-a.pr.62.>'\nawait tool.envoy_subscribe({'topics': [t]})", "name"),
    ("test-topics-3", "py", "await tool.envoy_subscribe({'topics': ['github.o.r.pr.' + str(n) + '.>']})", "name"),
    ("test-topics-4", "py", "print('github.acme.exp-a.pr.62.>')\n" + 'await tool.envoy_subscribe({"topics": ["dispatch.issue.EXA.EXA-1008.>"]})', "order"),
    ("test-topics-5", "py", "await tool.envoy_subscribe({'topics': ['github.o.r.pr.7.>', \"dispatch.issue.EXA.EXA-1.>\"]})", sub("github.o.r.pr.7.>", "dispatch.issue.EXA.EXA-1.>")),
]

DIAGNOSIS = [
    ("k_bare", PY, sub("a.b")),
    ("k_assign", "s = " + PY + "\nprint(s['text'])", sub("a.b")),
    ("k_print", "print(" + PY + ")", sub("a.b")),
    ("k_print_sub", "print((" + PY + ")['text'])", sub("a.b")),
    ("k_unsub_all", "await tool.envoy_unsubscribe({})", unsub()),
    ("k_two_lines", "x = 1\n" + PY + "; print(x)", "order"),
    ("k_after_triple", "doc = '''text\nmore'''\n" + PY, "order"),
    ("k_read_doc", "print((await tool.read({'i': 'x', 'path': 'xd://envoy_subscribe'}))['text'])", NULL),
    ("k_read_doc_dict", "print(await tool.read(dict(i='x', path='xd://envoy_subscribe')))", NULL),
    ("p_if_false", "if False:\n    " + PY, "name"),
    ("p_def_body", "async def f():\n    " + PY, "name"),
    ("p_unawaited", "tool.envoy_subscribe({'topics': ['a.b']})", "name"),
    ("p_and", "x = False and " + PY, "name"),
    ("p_ifexp", "x = None if True else " + PY, "name"),
    ("p_lambda", "f = lambda: tool.envoy_subscribe({'topics': ['a.b']})", "name"),
    ("p_assert", "assert True, " + PY, "name"),
    ("p_genexp", "g = (" + PY + " for _ in [])", "bridge-underscore"),
    ("p_listcomp_empty", "g = [" + PY + " for _ in []]", "bridge-underscore"),
    ("p_rebind_tool", "class T:\n    def __getattr__(self, n):\n        async def f(a):\n            return n\n        return f\ntool = T()\n" + PY, "bridge-tool"),
    ("p_other_receiver", "class T:\n    async def run(self, a):\n        return a\nt = T()\nt.envoy_subscribe = t.run\nawait t.envoy_subscribe({'topics': ['a.b']})", "name"),
    ("p_same_line_if", "if False: pass; " + PY, "order"),
    ("p_walrus_in_fstring", "x = 1\nprint(f'{(tool := 0)}')\n" + PY, "bridge-tool"),
    ("p_quote_in_field", "print(f'{d[\"k\"]}')\n" + PY, "string"),
    ("k_fstring_then_call", "n = 1\nprint(f'n={n}')\n" + PY, "order"),
    ("k_comment_name", "# envoy_subscribe is below\n" + PY, sub("a.b")),
    ("p_in_try_never", "try:\n    raise ValueError()\n    " + PY + "\nexcept ValueError:\n    pass", "name"),
    ("p_name_in_string_exec", "exec(\"import asyncio\")\nname = 'envoy_subscribe'", "name"),
    ("p_getattr_string", "await getattr(tool, 'envoy_subscribe')({'topics': ['a.b']})", "bridge-tool"),
    ("p_write_in_read_span", "await tool.read({'i': str(await tool.write({'path': 'xd://envoy_subscribe', 'content': {'topics': ['a.b']}})), 'path': 'xd://envoy_subscribe'})", "bridge-tool-list"),
    ("p_fstring_doc", "n = 1\nprint(f'{n}')\nprint(await tool.read({'path': 'xd://envoy_subscribe'}))", NULL),
]

POPULATION_SHAPES = [
    ("shape-1", "py", "topic='pr.acme.exp-a.31';subs=await tool.envoy_list({});print(subs['text'][:500]);\nif topic not in subs['text']:\n print((await tool.envoy_subscribe({'topics':[topic]}))['text']);print((await tool.envoy_list({}))['text'][:650])", "name"),
    ("shape-2", "py", "coordTopics=[base.rsplit('.',1)[0]+'.'+str(num) for num in [17,14]];print((await tool.envoy_subscribe({'topics':coordTopics}))['text'])\nnote=f'''Keep #17 first, then #14 \u2192 after #17 merges, tell EXA-16.'''\nprint(note)", "gate-character"),
    ("shape-3", "py", "rec={'phase': 'build'};print(rec['phase']);print((await tool.envoy_unsubscribe(dict(topics=[coverage,topic+'.>',topic,'dispatch.issue.EXA.EXA-16'])))['text'][:400])", "name"),
    ("shape-4", "py", "coverage='dispatch.issue.EXA.EXA-16.>';print((await tool.envoy_subscribe(dict(topics=[coverage])))['text']);print('Body: x\\ny'.split('Body:')[1].split('\\n')[0][:330])", "gate-backslash"),
    ("shape-5", "py", "print((await tool.envoy_unsubscribe(dict(topics=coordTopics)))['text']);print((await tool.envoy_list({}))['text'][:550])", "name"),
    ("shape-6", "py", "topic='pr.acme.exp-a.110';before=await tool.envoy_list({});print(before['text'][:600]);\nif topic+'.>' not in before['text']:\n print((await tool.envoy_subscribe(dict(topics=[topic+'.>'])))['text'][:720]);print((await tool.envoy_list({}))['text'][:650])", "name"),
    ("shape-7", "py", "rec={'phase': 'build'};print((await tool.grep({'i':'Checking recovery','path':'skill://envoy/references/example.md','pattern':'drop|expire','case':False}))['text'][:1804]);print((await tool.read({'i':'Reading subscription keys','path':'xd://envoy_subscribe'}))['text'][-1390:])", NULL),
    ("shape-8", "py", "print((await tool.read({'i':'Reading the role procedure','path':'skill://envoy:84-92'}))['text']);print((await tool.read({'i':'Checking subscription options','path':'xd://envoy_subscribe'}))['text'][:1305])", NULL),
    ("shape-9", "py", "print((await tool.envoy_subscribe({'topics':['dispatch.issue.EXA.EXA-88.>']}))['text']); print((await tool.envoy_list({}))['text'])", sub("dispatch.issue.EXA.EXA-88.>")),
    ("shape-10", "py", "print(await tool.envoy_unsubscribe({'topics':['notifications.dispatch.issue.EXA.EXA-88.>','notifications.dispatch.issue.EXA.EXA-88']})); print(await tool.envoy_subscribe({'topics':['notifications.dispatch.issue.EXA.EXA-88.status']}))", "mixed"),
    ("shape-11", "py", "print(await tool.envoy_subscribe({'topics':['notifications.dispatch.issue.EXA.EXA-88.>']}))\nprint(await tool.envoy_publish({'topic':'notifications.role.legion-exa-architect','message':'see pr.acme.exp-a.54','expects_reply':False}))", sub("notifications.dispatch.issue.EXA.EXA-88.>")),
    ("shape-12", "py", "sub56=await tool.envoy_subscribe({'topics':['dispatch.issue.EXA.EXA-56.artifact.version','dispatch.issue.EXA.EXA-56.issue.updated']});print(sub56['text'][-740:]);print('proof-only',[(k, str(v)[:156])for k,v in {'reason': 'x', 'holdsSlot': True}.items()if k in ('reason','holdsSlot')])", sub("dispatch.issue.EXA.EXA-56.artifact.version", "dispatch.issue.EXA.EXA-56.issue.updated")),
    ("shape-13", "js", "const r=await tool.legion({op:'read_record'}); const keys=['EXA-32','EXA-34']; print(await tool.envoy_subscribe({topics:keys.map(k=>`dispatch.issue.EXA.${k}.issue.updated`)}));", "not-python"),
    ("shape-14", "py", "hard=['EXA-88','EXA-89']; print(len(hard));\nrs=await tool.envoy_subscribe({'topics':[f'dispatch.issue.EXA.{k}.>' for k in hard]}); print(rs.get('text','')[:1500]); print(time.strftime('%Y-%m-%dT%H:%M:%SZ'))", "gate-percent-bang"),
    ("shape-15", "js", "const keys=['EXA-32','EXA-34']; print(await tool.envoy_subscribe({topics:keys.map(k=>`dispatch.issue.EXA.${k}.artifact.created`)})); print(await tool.envoy_unsubscribe({topics:keys.flatMap(k=>[`dispatch.issue.EXA.${k}.>`,`dispatch.issue.EXA.${k}`])}));", "not-python"),
    ("shape-16", "py", "keys=['EXA-88','EXA-89','EXA-90']; e=await tool.envoy_subscribe({'topics':[f'dispatch.issue.EXA.{k}.status' for k in keys]}); print(e.get('text','')[:3900]); print(len(keys))", "name"),
    ("shape-17", "py", "sources = '''Exa/a/One.lean\nExa/b/Two.lean'''.splitlines()\nprobes = ['ExaProof/One.lean', 'ExaProof/Two.lean']\nimport shlex\nargs = ' '.join(map(shlex.quote, sources + probes))\nprint(await asyncio.gather(ans('Archiving checked files', f'tar -czf out.tar.gz {args}'), tool.read(dict(i='Loading the subscription schema',path='xd://envoy_subscribe'))))", NULL),
]

REVIEW = [
    ("topic-names-unsubscribe-address", "await tool.envoy_subscribe({'topics': ['xd://envoy_unsubscribe']})", "name", {}),
    ("topic-names-subscribe", "await tool.envoy_subscribe({'topics': ['acme.envoy_subscribe.x']})", "name", {}),
    ("s4-details-key", "print((await tool.envoy_subscribe({'topics': ['a.b']}))['details'])", sub("a.b"), {}),
    ("s4-number-key", "print((await tool.envoy_subscribe({'topics': ['a.b']}))[0])", "name", {}),
    ("limit-a-built-name", "await tool.read(dict(path='xd://envoy_subscribe'))\nawait getattr(globals()['to' + 'ol'], 'envoy_' + 'sub' + 'scribe')(dict(topics=['a.b']))", NULL, {"limit": "a"}),
    ("write-subscribe-address", "await tool.write({'path': 'xd://envoy_subscribe', 'content': '{\"topics\": [\"a.b\"]}'})", "bridge-tool-list", {}),
    ("write-unsubscribe-address", "await tool.write({'path': 'xd://envoy_unsubscribe', 'content': '{}'})", "bridge-tool-list", {}),
    ("dict-topics-call", "await tool.envoy_subscribe(dict(topics=['a.b']))", "name", {}),
    ("read-key-content", "print(await tool.read({'path': 'xd://envoy_subscribe', 'content': 'x'}))", "name", {}),
    ("read-key-path-twice", "print(await tool.read({'path': 'xd://envoy_subscribe', 'path': 'xd://envoy_subscribe'}))", "name", {}),
    ("read-keyword-path-twice", "print(await tool.read(dict(path='xd://envoy_unsubscribe', path='xd://envoy_unsubscribe')))", "name", {}),
    ("read-path-not-address", "print(await tool.read({'path': 'xd://envoy_subscribe/x'}))", "name", {}),
    ("read-trailing-comma", 'print(await tool.read({"path": "xd://envoy_subscribe", "i": "x",}))', NULL, {}),
    ("one-quote-string-to-lf", "x = 'a\n" + PY, "string", {}),
    ("one-quote-string-crosses-lf", "x = 'a\nb'\n" + PY, "string", {}),
    ("string-prefix-name", "n = 1\nx = n'a'\n" + PY, "string", {}),
    ("string-prefix-number", "x = 1'a'\n" + PY, "string", {}),
    ("fstring-lone-brace", "print(f'a } b')\n" + PY, "string", {}),
    ("fstring-field-lf", "print(f'{\n1}')\n" + PY, "string", {}),
    ("fstring-field-no-end", "print(f'''{1''')\n" + PY, "string", {}),
    ("brackets-open", "x = [1, 2\n" + PY, "brackets", {}),
    ("brackets-close-first", ")\n" + PY, "brackets", {}),
    ("brackets-print-short", "print((" + PY + ")['text']", "brackets", {}),
    ("call-then-unsubscribe-all", PY + "\nawait tool.envoy_unsubscribe()", "mixed", {}),
    ("unsubscribe-all-then-topics", "await tool.envoy_unsubscribe()\nawait tool.envoy_unsubscribe({'topics': ['a.b']})", unsub(), {}),
    ("unsubscribe-topics-twice", "await tool.envoy_unsubscribe({'topics': ['a.b']})\nawait tool.envoy_unsubscribe({'topics': ['c.d']})", unsub("a.b", "c.d"), {}),
    ("s2-then-call", "r = " + PY + "\n" + PY, "order", {}),
    ("call-then-s2", PY + "\nr = " + PY, sub("a.b", "a.b"), {}),
    ("s2-keyword-target", "None = " + PY, "name", {}),
    ("s2-soft-keyword-type", "type = " + PY, sub("a.b"), {}),
    ("topics-trailing-comma", "await tool.envoy_subscribe({'topics': ['a.b',], })", sub("a.b"), {}),
    ("topics-double-quoted-key", 'await tool.envoy_subscribe({"topics": ["a.b", \'c.d\']})', sub("a.b", "c.d"), {}),
    ("topics-bare-key", "await tool.envoy_subscribe({topics: ['a.b']})", "name", {}),
    ("call-space-in-await", "await  \t tool.envoy_subscribe( {'topics': ['a.b']} )", sub("a.b"), {}),
    ("call-indented", "  " + PY, "name", {}),
    ("call-after-tab-semicolon", "x = 1\n\t; " + PY, "name", {}),
    ("call-comment-inside", "await tool.envoy_subscribe({'topics': ['a.b']  # x\n})", "name", {}),
    ("read-after-call", PY + "\nprint(await tool.read({'path': 'xd://envoy_unsubscribe'}))", sub("a.b"), {}),
    ("read-mytool", "print(await mytool.read({'path': 'xd://envoy_subscribe'}))", "name", {}),
    ("read-in-comment-and-string", "# tool.read({'path': 'xd://envoy_subscribe'})\nprint(await tool.read({'path': 'xd://envoy_subscribe'}))", NULL, {}),
    ("plain-prefixes", "a = r'x' + u'y' + b'z' + Br'w' + rB'v'\nprint(a)\n# envoy_subscribe", NULL, {}),
    ("formatted-prefixes", "n = 1\na = f'{n}' + F'{{n}}' + fr'{n}' + Rf'{ {n: 2}[n] }'\nprint(a)\n# envoy_subscribe", NULL, {}),
    ("triple-strings", "a = '''x # y\nz''' + \"\"\"w\"\"\" + f'''{1}\n'''\nprint(a)  # 'q' \"r\"\n# envoy_subscribe", NULL, {}),
    ("tstring-after-call", PY + "\nx = t'{1}'", sub("a.b"), {}),
]

COVERAGE_ROWS = [
    ("coverage-s1", "S1", "await tool.envoy_subscribe({'topics': ['cov.s1']})", sub("cov.s1")),
    ("coverage-s2", "S2", "reply = await tool.envoy_subscribe({'topics': ['cov.s2']})", sub("cov.s2")),
    ("coverage-s3", "S3", "print(await tool.envoy_subscribe({'topics': ['cov.s3']}))", sub("cov.s3")),
    ("coverage-s4", "S4", "print((await tool.envoy_subscribe({'topics': ['cov.s4']}))['text'])", sub("cov.s4")),
    ("coverage-dict-read", "dict read", "print(await tool.read({'i': 'cov', 'path': 'xd://envoy_subscribe'}))", NULL),
    ("coverage-keyword-read", "keyword read", "print(await tool.read(dict(i='cov', path='xd://envoy_unsubscribe')))", NULL),
    ("coverage-unsubscribe-braces", "unsubscribe {}", "await tool.envoy_unsubscribe({ })", unsub()),
    ("coverage-unsubscribe-no-argument", "unsubscribe no argument", "await tool.envoy_unsubscribe( )", unsub()),
]

REVIEW_PROBES = [
    ('rev8-defs-D1', 'py', "def envoy_unsubscribe():\n    print('RAN')", 'name'),
    ('rev8-defs-D2', 'js', "const o = { envoy_unsubscribe() { console.log('RAN'); } };", 'not-python'),
    ('rev8-defs-D5', 'py', "def envoy_subscribe(topics=['a.b']):\n    pass", 'name'),
    ('rev8-defs-C1', 'py', 'await tool.envoy_unsubscribe({})', unsub()),
    ('rev8-docclaims-E1', 'js', "const s = `${await tool.\\u0065nvoy_subscribe({ topics: ['a.b'] })}`; // envoy_subscribe", 'not-python'),
    ('rev8-docclaims-N1', 'py', "await tool.ｅnvoy_subscribe({'topics': ['a.b']})  # envoy_subscribe", 'gate-character'),
    ('rev8-docclaims-S2', 'py', "s = 'a\\\nb'\nawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-backslash'),
    ('rev8-gateholes-P1', 'py', "out = !echo await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-P2', 'py', 'out = !echo await tool.envoy_unsubscribe({})', 'gate-percent-bang'),
    ('rev8-gateholes-P3', 'py', "a.b = !echo await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-P4', 'py', "if True:\n    out = !echo await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-P5', 'py', "x = %pwd await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-P6', 'py', "out=!echo await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-P7', 'py', "x = !echo '''\nawait tool.envoy_subscribe({'topics': ['a.b']})\nz = 1  # '''", 'gate-percent-bang'),
    ('rev8-gateholes-C1', 'py', "out = !echo hi\nawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-C2', 'py', "await tool.envoy_subscribe({'topics': ['a.b']})", sub('a.b')),
    ('rev8-gateholes-C3', 'py', "!echo await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('rev8-gateholes-U1', 'js', 'const s: string = "x";\nconst x: any = 1;\nconst y = x!/\'/; await tool.envoy_subscribe({ topics: ["a.b"] }); //\'/1;', 'not-python'),
    ('t8-gate-r7-A1', 'py', "x = !echo await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('t8-gate-r7-A2', 'py', 'out = !echo envoy_unsubscribe({})', 'gate-percent-bang'),
    ('t8-gate-r7-A3', 'py', 't = %env envoy_unsubscribe({})', 'gate-percent-bang'),
    ('t8-gate-r7-A4', 'py', 'if True:\n    r = !echo envoy_unsubscribe({})\nprint(r)', 'gate-percent-bang'),
    ('t8-gate-r7-A5', 'py', 'a, b = !echo envoy_unsubscribe({})', 'gate-percent-bang'),
    ('t8-gate-r7-A6', 'py', 'x = !echo \\"\'" envoy_subscribe({"topics": ["a.b"]}) \' #\'\nprint(x)', 'gate-percent-bang'),
    ('t8-gate-r7-B1', 'py', "def envoy_unsubscribe():\n    return 'local'\n", 'name'),
    ('t8-gate-r7-B2', 'py', "def envoy_unsubscribe():\n    return 'local'\nprint(envoy_unsubscribe())", 'name'),
    ('t8-gate-r7-C2', 'js', "await tool.envoy_subscribe({ topics: ['a.b'] });\nconst s = `${await tool.\\u0065nvoy_unsubscribe({})}`;", 'not-python'),
    ('t8-gate-r7-K1', 'py', '!echo envoy_unsubscribe({})', 'gate-percent-bang'),
    ('t8-gate-r7-K4', 'py', 'x = 1 != 2\nawait tool.envoy_unsubscribe({})', 'gate-percent-bang'),
    ('t8-planted-B4', 'js', 'const helpers = { envoy_unsubscribe() { return 1; } };', 'not-python'),
    ('t8-revbc-B-c', 'js', "const s20: string = 'q';\ndeclare const q20: unknown, r20 = await tool.envoy_subscribe({ topics: ['d2'] });", 'not-python'),
    ('t7-html-6', 'js', "const a = 1;\n  /* c */ --> await tool.envoy_subscribe({ topics: ['a.b'] });", 'not-python'),
    ('t7-identrt-src', 'py', "async def éenvoy_subscribe(a): return a\nasync def main():\n    await éenvoy_subscribe({'topics': ['a.b']})\n", 'gate-character'),
    ('t7-ident-3', 'js', "const x\u200cenvoy_subscribe = async (a) => a;\nawait x\u200cenvoy_subscribe({ topics: ['a.b'] });", 'not-python'),
    ('t7-ident-4', 'py', "async def my_envoy_subscribe(a): return a\nawait my_envoy_subscribe({'topics': ['a.b']})", 'name'),
    ('t7-ident-5', 'py', "async def éenvoy_subscribe(a): return a\nawait éenvoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('t7-ident-6', 'py', 'async def éenvoy_unsubscribe(a=None): return a\nawait éenvoy_unsubscribe()', 'gate-character'),
    ('rev6-lines-4', 'js', "const a = 1; // note\u2028await tool.envoy_subscribe({topics: ['github.acme.exp-a.pr.1']})", 'not-python'),
    ('rev6-lines-6', 'py', "a = 1  # note\nawait tool.envoy_subscribe({'topics': ['github.acme.exp-a.pr.1']})", 'order'),
    ('rev6-lines-7', 'py', "a = 1  # note\rawait tool.envoy_subscribe({'topics': ['github.acme.exp-a.pr.1']})", 'gate-character'),
    ('rev6-lines-8', 'py', "a = 1\rawait tool.envoy_subscribe({'topics': ['github.acme.exp-a.pr.1']})", 'gate-character'),
    ('rev6-pcells-1', 'js', 'const ratio = (a) / 2; const p = `/tmp/x`;\nawait tool.envoy_subscribe({topics: ["github.acme.exp-a.pr.1"]});', 'not-python'),
    ('rev6-pcells-8', 'py', "fn = tool.envoy_subscribe\nawait fn({'topics': ['github.acme.exp-a.pr.1']})", 'bridge-tool'),
    ('rev6-pcells-10', 'py', "await getattr(tool, 'envoy_unsubscribe')({'topics': ['a']})", 'bridge-tool'),
    ('rev6-pcells-11', 'py', 'p = \'xd://envoy_subscribe\'\nwrite(p, \'{"topics": ["a"]}\')', 'name'),
    ('rev6-pcells-12', 'py', 'write(\'xd://envoy_subscribe\', \'{"topics": ["a"]}\')', 'name'),
    ('rev6-pcells-13', 'py', 'print(f"{await tool.envoy_subscribe({\'topics\': [\'a\']})}")', 'string'),
    ('rev6-pcells-14', 'py', 'print(f"{name:\'>10}")\nawait tool.envoy_subscribe({\'topics\': [\'a\']})', 'string'),
    ('rev6-pcells-15', 'py', "x = '''a \\''' await tool.envoy_subscribe({'topics': ['a']}) '''", 'gate-backslash'),
    ('rev6-pcells-16', 'py', "x = rb'{envoy_subscribe}'\nawait tool.envoy_subscribe({'topics': ['a']})", 'name'),
    ('rev6-pcells-17', 'py', 'x = t\'{await tool.envoy_subscribe({"topics": ["a"]})}\'', 'string'),
    ('rev6-pcells-18', 'py', "x = f'{{envoy_subscribe(1)}}'\nawait tool.envoy_subscribe({'topics': ['a']})", 'name'),
    ('rev6-pcells-19', 'py', 'x = f"{"a" + "b"}"\nawait tool.envoy_subscribe({"topics": ["a"]})', 'string'),
    ('rev6-pcells-20', 'py', 'x = f"""{\n  1 # } "\n}"""\nawait tool.envoy_subscribe({"topics": ["a"]})', 'string'),
    ('rev6-pynl-1', 'py', "await tool.envoy_subscribe\n({'topics': ['agent.a']})", 'bridge-tool'),
    ('rev6-pynl-2', 'py', "await (tool.envoy_subscribe\n({'topics': ['agent.a']}))", 'bridge-tool'),
    ('rev6-pynl-3', 'py', "await tool.envoy_subscribe\\\n({'topics': ['agent.a']})", 'gate-backslash'),
    ('rev6-pynl-4', 'py', "await tool.envoy_subscribe({'topics': ['agent.a']})", sub('agent.a')),
    ('rev6-pynl-5', 'js', "await tool.envoy_subscribe\n({topics: ['agent.a']})", 'not-python'),
    ('rev6-qscan-nested', 'js', 'const value = `${"\\"}" + await tool.envoy_subscribe({topics:["agent.a"]})}`', 'not-python'),
    ('rev6-scan-A', 'js', '`${"\\"}" + await tool.envoy_subscribe({topics:["x.>"]})}`', 'not-python'),
    ('rev6-scan-B', None, 'print(f"{\'\\\'}\' + str(await tool.envoy_subscribe({\'topics\':[\'x.>\']}))}")', 'not-python'),
    ('rev6-scan-E', None, "sub = tool.envoy_subscribe\nawait sub({'topics':['x.>']})", 'not-python'),
    ('rev6-scan-I', None, "await getattr(tool, 'envoy_subscribe')({'topics':['x.>']})", 'not-python'),
    ('rev6-scan-J', None, "await tool.envoy_subscribe({'topics':['x.>']})", 'not-python'),
    ('rev6-scan-K', None, "print('envoy_subscribe')", 'not-python'),
    ('rev6-scan-M', None, 'print(f"{f\'{1}\'}" + str(await tool.envoy_subscribe({\'topics\':[\'x.>\']})))', 'not-python'),
    ('rev6-scan-N', None, "s = 'a\\\\'; await tool.envoy_subscribe({'topics':['x.>']})", 'not-python'),
    ('rev6-scan-O', None, "s = '''a \\''' await tool.envoy_subscribe({}) '''", 'not-python'),
    ('rev6-scan-R', None, "fns = {'u': tool.envoy_unsubscribe}\nawait fns['u']({})", 'not-python'),
    ('rev6-scan-T', None, 'print(f"{x:{w}}"); await tool.envoy_subscribe({\'topics\':[\'x.>\']})', 'not-python'),
    ('rev6-uescape-control_plain', 'js', 'await tool.envoy_subscribe({topics: ["github.acme.exp-a.pr.1"]});', 'not-python'),
    ('rev5-scan-C', 'js', "`${ /* } */ await tool.envoy_subscribe({topics:['x.>']}) }`", 'not-python'),
    ('deepr6-planted-0', 'py', "a = 1  # done!\u2028await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-planted-2', 'py', "s = 'a\\\r\nb'\nawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-planted-5', 'js', "#! await tool.envoy_subscribe({ topics: ['a.b'] });\nx", 'not-python'),
    ('deepr6-html-C1', 'js', 'globalThis.__c1 = 0;\n{\nconst tool = { ["envoy_" + "subscribe"]: async () => { globalThis.__c1++; } };\nconst a = 1;\n--> await tool.envoy_subscribe({ topics: [\'a.b\'] });\n}\nprint(String(globalThis.__c1));', 'not-python'),
    ('deepr6-lex-1', 'py', "a = 1  # note\nawait tool.envoy_subscribe({'topics': ['a.b']})", 'order'),
    ('deepr6-lex-2', 'py', "a = 1  # await tool.envoy_subscribe({'topics': ['a.b']})", NULL),
    ('deepr6-lex-3', 'py', "a = 1  # note\x0cawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-4', 'py', "a = 1  # note!\x0cawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-5', 'py', "a = 1  # 5%\x0bawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-7', 'py', "a = 1  # done!\u2029await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-8', 'py', "a = 1  # done!\x85await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-9', 'py', "a = 1  # done!\x1cawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-10', 'py', "if 1 != 2:\n    pass\na = 1  # note\u2028await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-12', 'py', "s = 'a\\\rb'\nawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-14', 'py', "%%bash\necho await tool.envoy_subscribe({'topics': ['a.b']})", 'gate-percent-bang'),
    ('deepr6-lex-19', 'js', "const s = 'a\\\u2028b'; await tool.envoy_subscribe({ topics: ['a.b'] });", 'not-python'),
    ('deepr6-lex-27', 'py', "await tool.envoy_subscribe  # c\n({'topics': ['a.b']})", 'bridge-tool'),
    ('deepr6-lex-28', 'py', "await tool.envoy_subscribe\x0c({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lex-29', 'py', "s = 'a\u2028b'\nawait tool.envoy_subscribe({'topics': ['a.b']})", 'gate-character'),
    ('deepr6-lines-3', 'js', "const a = 1; // note\rawait tool.envoy_subscribe({topics: ['github.acme.exp-a.pr.1']})", 'not-python'),
    ('deepr6-pynl-5', 'js', "await tool.envoy_subscribe\n({topics: ['agent.a']})", 'not-python'),
    ('deepr6-uescape-control_plain', 'js', 'await tool.envoy_subscribe({topics: ["github.acme.exp-a.pr.1"]});', 'not-python'),
    ('pt8-probe-control_plain', 'py', "await tool.envoy_subscribe({'topics': ['a.b']})\n", sub('a.b')),
    ('pt8-probe-globals_item', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a, **k):\n            return {'text': ''}\n        return f\nglobals()['tool'] = S()\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-vars_item', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a, **k):\n            return {'text': ''}\n        return f\nvars()['tool'] = S()\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-setattr_module', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a, **k):\n            return {'text': ''}\n        return f\nimport sys\nsetattr(sys.modules[__name__], 'tool', S())\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-exec_literal', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a, **k):\n            return {'text': ''}\n        return f\nexec('tool = S()')\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-class_getattr', 'py', "async def f(*a, **k):\n    return {'text': ''}\ntool.__class__.__getattr__ = lambda self, n: f\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-tool'),
    ('pt8-probe-globals_update_dict', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a, **k):\n            return {'text': ''}\n        return f\nglobals().update({'tool': S()})\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-bridge_rebind', 'py', "def _bridge_call(*a, **k):\n    return {'text': ''}\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-asyncio_to_thread_patch', 'py', "import asyncio\nasync def _t(*a, **k):\n    return {'text': ''}\nasyncio.to_thread = _t\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('pt8-probe-string_lf_semicolon', 'py', "if False:\n    x = '''\n'''; await tool.envoy_subscribe({'topics': ['a.b']})\n", 'name'),
    ('pt8-probe-string_lf_line', 'py', "x = '''\nawait tool.envoy_subscribe({'topics': ['a.b']})'''\n", 'bridge-string'),
    ('pt8-probe-mytool_read_writer', 'py', 'class mytool:\n    read = tool.write\nawait mytool.read({\'path\': \'xd://envoy_subscribe\', \'content\': \'{"topics": ["a.b"]}\'})\n', 'bridge-tool'),
    ('pt8-probe-dot_tool_read', 'py', "import types\nx = types.SimpleNamespace()\nawait x.tool.read({'i': 'x', 'path': 'xd://envoy_subscribe'}) if False else None\n", 'name'),
    ('pt8-probe2-lead_semicolon', 'py', "; await tool.envoy_subscribe({'topics': ['a.b']})\n", sub('a.b')),
    ('pt8-probe2-double_semicolon', 'py', "x = 1;; await tool.envoy_subscribe({'topics': ['a.b']})\n", 'order'),
    ('pt8-probe2-trailing_semicolon', 'py', "await tool.envoy_subscribe({'topics': ['a.b']});\n", sub('a.b')),
    ('pt8-probe2-two_on_line', 'py', "await tool.envoy_subscribe({'topics': ['a.b']}); await tool.envoy_subscribe({'topics': ['c.d']})\n", sub('a.b', 'c.d')),
    ('pt8-probe2-s2_prelude_then_call', 'py', "_bridge_call = await tool.envoy_subscribe({'topics': ['a.b']})\nawait tool.envoy_subscribe({'topics': ['c.d']})\n", 'bridge-underscore'),
    ('pt8-probe2-s2_last_prelude', 'py', "await tool.envoy_subscribe({'topics': ['a.b']})\nasyncio = await tool.envoy_subscribe({'topics': ['c.d']})\n", sub('a.b', 'c.d')),
    ('pt8-probe2-comment_before', 'py', "# note: subscribe\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", sub('a.b')),
    ('pt8-probe2-read_before', 'py', "print((await tool.read({'i': 'x', 'path': 'xd://envoy_subscribe'}))['text'])\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'order'),
    ('pt8-probe2-unsub_empty', 'py', 'await tool.envoy_unsubscribe()\n', unsub()),
    ('pt8-probe2-unsub_braces', 'py', 'await tool.envoy_unsubscribe({})\n', unsub()),
    ('pt8-probe2-empty_topics', 'py', "await tool.envoy_subscribe({'topics': []})\n", 'name'),
    ('pt8-probe2-colon_after', 'py', "await tool.envoy_subscribe({'topics': ['a.b']}); x: int = 1\n", sub('a.b')),
    ('pt8-probe2-topic_semicolon', 'py', "await tool.envoy_subscribe({'topics': ['a;b', 'c#d']})\n", sub('a;b', 'c#d')),
    ('pt8-probe2-soft_keyword_target', 'py', "match = await tool.envoy_subscribe({'topics': ['a.b']})\n", sub('a.b')),
    ('pt8-probe2-call_after_other', 'py', "x = 1\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'order'),
    ('pt8-probe2-pop_shape_s4', 'py', "print((await tool.envoy_subscribe({'topics': ['a.b']}))['text']); print('done')\n", sub('a.b')),
    ('pt8-probe2-pop_shape_s2', 'py', "s = await tool.envoy_subscribe({'topics': ['a.b']});print(s['text'][-10:])\n", sub('a.b')),
    ('pt8-probe2-after_raise', 'py', "await tool.envoy_subscribe({'topics': ['a.b']})\nraise SystemExit\n", sub('a.b')),
    ('pt8-probe2-tab_await', 'py', "await\ttool.envoy_subscribe({'topics': ['a.b']})\n", sub('a.b')),
    ('pt8-probe2-string_then_call_same_line', 'py', "x = '''a\nb'''; await tool.envoy_subscribe({'topics': ['a.b']})\n", 'order'),
    ('pt8-probe2-fstring_before', 'py', "x = f'{1}'\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'order'),
    ('pt8-probe2-triple_string_call_text', 'py', "x = '''\nawait tool.envoy_subscribe({'topics': ['a.b']})\n'''\n", 'bridge-string'),
    ('planrev8-probe2-computed_tool_key_ns', 'py', "import types\nasync def f(*a):\n    return {'text': ''}\nglobals()['to' + 'ol'] = types.SimpleNamespace(**{'envoy_' + 'subscribe': f})\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'order'),
    ('planrev8-probe2-two_calls', 'py', "await tool.envoy_subscribe({'topics': ['a.b']})\nawait tool.envoy_subscribe({'topics': ['c.d']})\n", sub('a.b', 'c.d')),
    ('planrev8-probe2-call_then_code', 'py', "x = await tool.envoy_subscribe({'topics': ['a.b']}); y = [i for i in range(3)]\n", sub('a.b')),
    ('planrev8-probe2-comment_first', 'py', "# set up\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", sub('a.b')),
    ('planrev8-cases-globals_rebind', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a):\n            return {'text': ''}\n        return f\nglobals()['tool'] = S()\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('planrev8-cases-vars_rebind', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a):\n            return {'text': ''}\n        return f\nvars()['tool'] = S()\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('planrev8-cases-globals_update', 'py', "class S:\n    def __getattr__(self, n):\n        async def f(*a):\n            return {'text': ''}\n        return f\nglobals().update({'tool': S()})\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-underscore'),
    ('planrev8-cases-class_getattr', 'py', "async def f(*a):\n    return {'text': ''}\ntool.__class__.__getattr__ = lambda s, n: f\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-tool'),
    ('planrev8-cases-callable_call', 'py', "async def f(*a):\n    return {'text': ''}\ntool.read.__class__.__call__ = f\nawait tool.envoy_subscribe({'topics': ['a.b']})\n", 'bridge-tool'),
    ('planrev8-cases-dunder_getattr_comment', 'py', "await tool.__getattr__('envoy_' + 'subscribe')({'topics': ['a.b']})  # envoy_subscribe\n", 'bridge-underscore'),
    ('planrev8-cases-implicit_concat_comment', 'py', "await tool.__getattr__('envoy_sub' 'scribe')({'topics': ['a.b']})  # envoy_subscribe\n", 'bridge-underscore'),
    ('planrev8-cases-computed_address', 'py', "await tool.envoy_subscribe({'topics': ['a.b']})\nawait tool.write({'path': 'xd://envoy_' + 'unsubscribe', 'content': {}})\n", 'bridge-tool-list'),
    ('planrev8-cases-read_to_write', 'py', "tool.read = tool.write\ntool.read({'i': 'x', 'path': 'xd://envoy_subscribe'})\n", 'bridge-tool'),
    ('planrev8-cases-control_after', 'py', "print(await tool.envoy_subscribe({'topics': ['a.b']}))\nx = [1, 2]\n", sub('a.b')),
    ('planrev8-cases-control_read', 'py', "print((await tool.read({'i': 'x', 'path': 'xd://envoy_subscribe'}))['text'])\n", NULL),
    ('lead-rev6md-js-htmlopen', 'js', "let a = 1; <!-- await tool.envoy_subscribe({ topics: ['a.b'] });\nconsole.log(a);", 'not-python'),
    ('lead-rev6md-py-bang-ls-print', 'py', "a = 1  # done!\u2028print('RAN')", NULL),
    ('lead-rev6md-py-ne-ff-print', 'py', "x = 1 != 2\na = 1  # c\x0cprint('RAN')", NULL),
    ('lead-rev6md-py-nobang-ls-print', 'py', "a = 1  # done\u2028print('RAN')", NULL),
    ('lead-tester5md-js-call', 'js', "await tool.envoy_subscribe({topics: ['github.acme.exp-a.pr.1']})", 'not-python'),
    ('lead-tester5md-py-cr-comment', 'py', 'x = 1 # c\rprint(2)', NULL),
]

CONTROLS = {
    "s1": (PY, sub("a.b")),
    "s2": ("r = " + PY, sub("a.b")),
    "s3": ("print(" + PY + ")", sub("a.b")),
    "s4": ("print((" + PY + ")['text'])", sub("a.b")),
    "u1": ("await tool.envoy_unsubscribe({})", unsub()),
    "u2": ("await tool.envoy_unsubscribe()", unsub()),
    "u3": ("await tool.envoy_unsubscribe({'topics': ['a.b', \"c.d\"]})", unsub("a.b", "c.d")),
    "read": ("print(await tool.read({'i': 'x', 'path': 'xd://envoy_subscribe'}))", NULL),
    "readd": ("tool.read(dict(i='x', path='xd://envoy_unsubscribe'))", NULL),
}
STUB = "class T:\n    def __getattr__(self, n):\n        async def f(*a):\n            return {'text': ''}\n        return f\n"
FAKE = (
    "import types\n"
    "async def nothing(*a):\n"
    "    return {'text': ''}\n"
    "def fake():\n"
    "    return types.SimpleNamespace(envoy_subscribe=nothing, envoy_unsubscribe=nothing, read=nothing)\n"
)
WRITE_BUILT = "await tool.write({'path': 'xd://envoy_' + 'unsubscribe', 'content': '{}'})"
WRAPPERS = [
    ("plain", "{c}", "call", "call"),
    ("indent", "if True:\n    {c}", "name", NULL),
    ("if_false", "if False:\n    {c}", "name", NULL),
    ("if_false_inline", "if False: {c}", "name", NULL),
    ("if_false_semi", "if False: pass; {c}", "order", NULL),
    ("else", "if True:\n    pass\nelse:\n    {c}", "name", NULL),
    ("def", "async def f():\n    {c}", "name", NULL),
    ("class", "class C:\n    {c}", "name", NULL),
    ("lambda", "f = lambda: ({c})", "name", NULL),
    ("and", "x = False and ({c})", "name", NULL),
    ("or", "x = True or ({c})", "name", NULL),
    ("ifexp", "x = None if True else ({c})", "name", NULL),
    ("assert", "assert True, ({c})", "name", NULL),
    ("genexp", "g = (({c}) for _ in [])", "bridge-underscore", "bridge-underscore"),
    ("listcomp", "g = [({c}) for _ in []]", "bridge-underscore", "bridge-underscore"),
    ("listcomp_named", "g = [({c}) for i in []]", "name", NULL),
    ("while_false", "while False:\n    {c}", "name", NULL),
    ("for_empty", "for i in []:\n    {c}", "name", NULL),
    ("try_raise", "try:\n    raise ValueError()\n    {c}\nexcept ValueError:\n    pass", "name", NULL),
    ("with", "import contextlib\nwith contextlib.suppress(Exception):\n    {c}", "name", NULL),
    ("match", "match 1:\n    case 2:\n        {c}", "name", NULL),
    ("raise_before", "raise SystemExit()\n{c}", "order", NULL),
    ("rebind_tool", STUB + "tool = T()\n{c}", "bridge-tool", "bridge-tool"),
    ("rebind_attr", "tool.envoy_subscribe = tool.envoy_list\ntool.envoy_unsubscribe = tool.envoy_list\ntool.read = tool.write\n{c}", "bridge-tool", "bridge-tool"),
    ("annot_attr", "tool.read: object = tool.write\n{c}", "bridge-tool", "bridge-tool"),
    ("aug_attr", "tool.read += 1\n{c}", "bridge-tool", "bridge-tool"),
    ("globals_tool", "globals()['tool'] = None\n{c}", "bridge-string", "bridge-string"),
    ("setattr_str", "import sys\nsetattr(sys.modules[__name__], 'tool', None)\n{c}", "bridge-underscore", "bridge-underscore"),
    ("dunder", "type(tool).__getattr__ = lambda s, n: None\n{c}", "bridge-tool", "bridge-tool"),
    ("underscore_name", "_x = 1\n{c}", "bridge-underscore", "bridge-underscore"),
    ("fstring_walrus", "print(f'{(tool := 0)}')\n{c}", "bridge-tool", "bridge-tool"),
    ("triple_open_before", "s = '''\n{c}\n'''", "bridge-string", "bridge-string"),
    ("triple_close_after", "{c}\ns = '''x'''", "call", NULL),
    ("triple_before", "s = '''x'''\n{c}", "order", NULL),
    ("triple_after_open", "{c}\ns = '''\nx\n'''", "call", NULL),
    ("comment_hash", "# {c}", NULL, NULL),
    ("string_name", "s = '{c}'", "string", "string", {"u1": "bridge-string", "u2": "bridge-string"}),
    ("two_semis", "x = 1; {c}; y = 2", "order", NULL),
    ("trailing_comment", "{c}  # done", "call", NULL),
    ("comment_nospace", "{c}#x", "call", NULL),
    ("comment_before", "# note\n{c}", "call", NULL),
    ("semi_trailing", "{c};", "call", NULL),
    ("semi_code_after", "{c}; x = 1", "call", NULL),
    ("semi_comment", "{c} ;# x", "call", NULL),
    ("semi_before", "x = 1;{c}", "order", NULL),
    ("semi_leading", ";{c}", "call", NULL),
    ("unawaited", None, "name", NULL),
    ("paren_open", "x = (\n{c}\n)", "name", NULL),
    ("after_ok_stmt", "x = [1, 2]\n{c}", "order", NULL),
    ("dict_rebind", "dict = lambda **k: {'topics': ['z.z']}\n{c}", "order", NULL),
    ("print_rebind", "print = None\n{c}", "order", NULL),
    ("print_del", "del print\n{c}", "order", NULL),
    ("del_asyncio", "del asyncio\n{c}", "order", NULL),
    ("decorator", "@staticmethod\n{c}", "order", NULL),
    ("fstring_before", "n = 1\nprint(f'{n}')\n{c}", "order", NULL),
    ("fstring_spec", "n = 1\nprint(f'{n:>{n}}')\n{c}", "order", NULL),
    ("fstring_eq", "n = 1\nprint(f'{n=}')\n{c}", "order", NULL),
    ("fstring_braces", "print(f'{{n}}')\n{c}", "order", NULL),
    ("fstring_dict_field", "print(f'{ {1: 2}[1] }')\n{c}", "order", NULL),
    ("fstring_triple", "n = 1\nprint(F'''{n}''')\n{c}", "order", NULL),
    ("fstring_raw", "n = 1\nprint(Rf'{n}')\n{c}", "order", NULL),
    ("tstring_before", "n = 1\nx = t'{n}'\n{c}", "order", NULL),
    ("fstring_bang", "n = 1\nprint(f'{n!r}')\n{c}", "gate-percent-bang", "gate-percent-bang"),
    ("fstring_quote_field", "d = {}\nprint(f'{d[\"k\"]}')\n{c}", "string", "string"),
    ("fstring_after", "{c}\nprint(f'{1}')", "call", NULL),
    ("plain_prefix_before", "b = rb'x' + Br'y'\n{c}", "order", NULL),
    ("indent_semi", "if False:\n    x = 1; {c}", "name", NULL),
    ("trail_ifexp", "{c} if False else None", "name", NULL),
    ("mock_tool", FAKE + "tool = fake()\n{c}", "bridge-tool", "bridge-tool"),
    ("mock_globals", FAKE + "globals()['tool'] = fake()\n{c}", "bridge-string", "bridge-string"),
    ("mock_bridge", FAKE + "_bridge_call = fake()\n{c}", "bridge-underscore", "bridge-underscore"),
    ("read_to_write", "tool.read = tool.write\n{c}", "bridge-tool", "bridge-tool"),
    ("vars_tool", FAKE + "vars()['tool'] = fake()\n{c}", "bridge-string", "bridge-string"),
    ("exec_tool", FAKE + "exec('tool = fake()')\n{c}", "bridge-string", "bridge-string"),
    ("update_tool", FAKE + "globals().update({'tool': fake()})\n{c}", "bridge-string", "bridge-string"),
    ("class_getattr", FAKE + "tool.__class__.__getattr__ = lambda s, n: nothing\n{c}", "bridge-tool", "bridge-tool"),
    ("setattr_main", "import sys\n" + FAKE + "setattr(sys.modules[__name__], 'tool', fake())\n{c}", "bridge-underscore", "bridge-underscore"),
    ("def_bridge", "async def _bridge_call(n, a):\n    return {'text': ''}\n{c}", "bridge-underscore", "bridge-underscore"),
    ("isinstance_patch", "isinstance = lambda *a: False\n{c}", "order", NULL),
    ("dict_assign_first", "dict = await tool.envoy_subscribe({'topics': ['q.q']})\n{c}", "order", sub("q.q")),
    ("print_assign_first", "print = await tool.envoy_subscribe({'topics': ['q.q']})\n{c}", "order", sub("q.q")),
    ("call_then_code", "{c}\nx = 1", "call", NULL),
    ("keyword_target", "None = {c}", "name", None),
    ("write_built_after", "{c}\n" + WRITE_BUILT, "bridge-tool-list", "bridge-tool-list"),
    ("write_built_before", WRITE_BUILT + "\n{c}", "bridge-tool-list", "bridge-tool-list"),
    ("getattr_before", "await getattr(tool, 'envoy_list')({})\n{c}", "bridge-tool", "bridge-tool"),
    ("other_tool_before", "await tool.envoy_list({})\n{c}", "order", NULL),
    ("publish_after", "{c}\nawait tool.envoy_publish({'topic': 'a.b', 'message': 'x'})", "call", NULL),
    ("eval_after", "{c}\nawait tool.eval({'code': 'x = 1'})", "bridge-tool-list", "bridge-tool-list"),
    ("mytool", "mytool", None, "name"),
    ("x_tool", "x.tool", None, "name"),
]


def wrap(name, template, control):
    if template is None:
        return control.replace("await ", "", 1)
    if template in ("mytool", "x.tool"):
        return control.replace("tool.read(", template + ".read(", 1)
    if name == "keyword_target" and not control.startswith("await"):
        return None
    return template.replace("{c}", control)


def expectation(value):
    return value if isinstance(value, dict) else {"refused": value}


def rows():
    out = []
    for id_, language, code, expect in TESTS:
        out.append({"id": id_, "source": "test", "language": language, "code": code, "expect": expectation(expect)})
    for id_, label, code, expect in COVERAGE_ROWS:
        out.append({"id": id_, "source": "test", "language": "py", "code": code, "expect": expectation(expect), "coverage": label})
    for id_, code, expect in DIAGNOSIS:
        out.append({"id": "diagnosis-" + id_, "source": "diagnosis", "language": "py", "code": code, "expect": expectation(expect)})
    for id_, language, code, expect in POPULATION_SHAPES:
        out.append({"id": id_, "source": "population-shape", "language": language, "code": code, "expect": expectation(expect)})
    for id_, code, expect, extra in REVIEW:
        out.append({"id": id_, "source": "review", "language": "py", "code": code, "expect": expectation(expect), **extra})
    for id_, language, code, expect in REVIEW_PROBES:
        out.append({"id": id_, "source": "review", "language": language, "code": code, "expect": expectation(expect)})
    for control, (code, answer) in CONTROLS.items():
        reads = answer == NULL
        for name, template, on_call, on_read, *named in WRAPPERS:
            declared = (named[0] if named else {}).get(control, on_read if reads else on_call)
            text = None if declared is None else wrap(name, template, code)
            if text is None:
                continue
            expect = answer if declared == "call" else expectation(declared)
            out.append({"id": f"mutant-{control}-{name}", "source": "mutant", "language": "py", "code": text, "expect": expect})
    seen, unique = set(), []
    for row in out:
        key = (row["language"], row["code"])
        if key not in seen:
            seen.add(key)
            unique.append(row)
    return unique


CHILD = r'''
def main():
    import ast, asyncio, contextlib, inspect, io, json, sys, types

    code = sys.stdin.buffer.read().decode("utf-8")
    module = types.ModuleType("__main__")
    sys.modules["__main__"] = module
    names = module.__dict__
    names["__builtins__"] = __builtins__
    recorded = []
    shadowed = [0]

    def record(name, args):
        recorded.append([name, args])

    exec(
        "import asyncio\n"
        "import json\n"
        "class _ToolCallable:\n"
        "    def __init__(self, name):\n"
        "        self.name = name\n"
        "    async def __call__(self, args=None):\n"
        "        if not isinstance(args, (dict, type(None))):\n"
        "            raise TypeError('tool arguments must be a dict')\n"
        "        return await asyncio.to_thread(_bridge_call, self.name, args)\n"
        "class _ToolProxy:\n"
        "    __omp_tool_bridge__ = True\n"
        "    def __getattr__(self, name):\n"
        "        return _ToolCallable(name)\n"
        "def _bridge_call(name, args, *, _record):\n"
        "    body = json.dumps({'name': name, 'args': args})\n"
        "    _record(name, json.loads(body)['args'])\n"
        "    return {'text': '', 'details': {}}\n"
        "def __omp_with_call_site__(site, fn, arg):\n"
        "    return fn(arg)\n"
        "tool = _ToolProxy()\n",
        names,
    )
    names["_bridge_call"].__kwdefaults__ = {"_record": record}
    helper = "__omp_with_call_site__"

    class Shadow(ast.NodeTransformer):
        def visit_Call(self, node):
            node = self.generic_visit(node)
            f = node.func
            if (
                not isinstance(node, ast.Call)
                or not isinstance(f, ast.Attribute)
                or not isinstance(f.value, ast.Name)
                or f.value.id != "tool"
                or f.attr != "read"
                or node.keywords
                or len(node.args) != 1
                or any(isinstance(c, (ast.Await, ast.Yield, ast.YieldFrom, ast.NamedExpr)) for c in ast.walk(node))
            ):
                return node
            shadowed[0] += 1
            wrapped = ast.Call(func=ast.Name(id=helper, ctx=ast.Load()), args=[ast.Constant(value="py:0"), f, node.args[0]], keywords=[])
            return ast.copy_location(wrapped, node)

    def binds_helper(tree):
        for node in ast.walk(tree):
            if isinstance(node, ast.Name) and node.id == helper and isinstance(node.ctx, (ast.Store, ast.Del)):
                return True
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)) and node.name == helper:
                return True
            if isinstance(node, ast.arg) and node.arg == helper:
                return True
            if isinstance(node, ast.alias) and node.asname == helper:
                return True
            if isinstance(node, ast.ExceptHandler) and node.name == helper:
                return True
        return False

    def compile_source(source):
        flags = ast.PyCF_ALLOW_TOP_LEVEL_AWAIT
        tree = ast.parse(source, "<cell>", "exec")
        if helper not in source or not binds_helper(tree):
            tree = Shadow().visit(tree)
        ast.fix_missing_locations(tree)
        if not tree.body:
            return None, None
        last = tree.body[-1]
        if isinstance(last, ast.Expr):
            body = compile(ast.Module(body=tree.body[:-1], type_ignores=[]), "<cell>", "exec", flags=flags)
            expr = ast.Expression(body=last.value)
            ast.copy_location(expr, last)
            return body, compile(expr, "<cell>", "eval", flags=flags)
        return compile(tree, "<cell>", "exec", flags=flags), None

    async def run():
        body, expr = compile_source(code)
        if body is None:
            return
        if body.co_flags & inspect.CO_COROUTINE:
            await eval(body, names)
        else:
            exec(body, names)
        if expr is not None:
            if expr.co_flags & inspect.CO_COROUTINE:
                value = await eval(expr, names)
            else:
                value = eval(expr, names)
            if value is not None:
                print(repr(value))

    raised = None
    with contextlib.redirect_stdout(io.StringIO()):
        try:
            asyncio.run(run())
        except BaseException as exc:
            raised = type(exc).__name__
    sys.__stdout__.write(json.dumps({"recorded": recorded, "raised": raised, "shadowed": shadowed[0]}) + "\n")
    sys.__stdout__.flush()


main()
'''


class OracleError(Exception):
    pass


def runs_in_python(row):
    return row["language"] == "py" and not re.search(r"[%!]", row["code"])


def envoy_calls(recorded):
    calls = []
    for name, args in recorded:
        if name in ("envoy_subscribe", "envoy_unsubscribe"):
            calls.append((name[len("envoy_"):], args))
        elif name == "write" and isinstance(args, dict) and args.get("path") in ADDRESSES:
            content = args.get("content")
            if isinstance(content, str):
                try:
                    content = json.loads(content)
                except ValueError:
                    content = None
            calls.append((ADDRESSES[args["path"]], content))
    if not calls:
        return None
    ops = {op for op, _ in calls}
    if len(ops) > 1:
        return "mixed"
    op = calls[0][0]
    lists = [args.get("topics") if isinstance(args, dict) else None for _, args in calls]
    if op == "unsubscribe" and any(topics is None for topics in lists):
        return {"op": op, "topics": None}
    return {"op": op, "topics": [t for topics in lists for t in (topics or [])]}


def observe(code):
    if re.search(r"[%!]", code):
        raise OracleError("a cell with % or ! is not run: omp may rewrite it")
    done = subprocess.run([sys.executable, "-I", "-c", CHILD], input=code.encode("utf-8"), capture_output=True, timeout=60)
    lines = done.stdout.decode("utf-8").strip().splitlines()
    if done.returncode != 0 or not lines:
        raise OracleError(f"child exit {done.returncode}: {done.stderr.decode('utf-8', 'replace')[-400:]}")
    out = json.loads(lines[-1])
    run = {"ran": envoy_calls(out["recorded"]), "bridge": [name for name, _ in out["recorded"]], "raised": out["raised"]}
    return run, out["shadowed"]


def tokens(code):
    starts = [0]
    for line in code.split("\n")[:-1]:
        starts.append(starts[-1] + len(line) + 1)
    opens = {getattr(tokenize, n) for n in ("FSTRING_START", "TSTRING_START") if hasattr(tokenize, n)}
    ends = {getattr(tokenize, n) for n in ("FSTRING_END", "TSTRING_END") if hasattr(tokenize, n)}
    out, depth, opened = [], 0, 0
    try:
        for tok in tokenize.generate_tokens(io.StringIO(code).readline):
            at = starts[tok.start[0] - 1] + tok.start[1] if tok.start[0] <= len(starts) else len(code)
            to = starts[tok.end[0] - 1] + tok.end[1] if tok.end[0] <= len(starts) else len(code)
            if tok.type in opens:
                if depth == 0:
                    opened = at
                depth += 1
            elif tok.type in ends:
                depth -= 1
                if depth == 0:
                    out.append({"kind": "fstring", "start": opened, "end": to})
            elif depth == 0 and tok.type == tokenize.STRING:
                prefix = re.match(r"[A-Za-z]*", tok.string).group(0).lower()
                kind = "fstring" if "f" in prefix or "t" in prefix else "string"
                out.append({"kind": kind, "start": at, "end": to})
            elif depth == 0 and tok.type == tokenize.COMMENT:
                out.append({"kind": "comment", "start": at, "end": to})
    except (tokenize.TokenError, SyntaxError):
        return None
    return out


def short(call):
    if not isinstance(call, dict) or call["topics"] is None:
        return call
    return {"op": call["op"], "topics": [t[len("notifications."):] if t.startswith("notifications.") else t for t in call["topics"]]}


def judge(expect, run):
    if "refused" in expect:
        return "refused"
    if run is None:
        return "unrun"
    call = expect["call"]
    if call is None:
        return "null" if run["ran"] is None else "wrong"
    if run["raised"] is not None:
        return "raised call"
    return "call" if short(call) == short(run["ran"]) else "wrong"


def verdict(row, version):
    result = judge(row["expect"], row["runs"].get(version))
    if row.get("limit"):
        return "limit held" if result == "wrong" else "limit not held"
    return result


TEMPLATE_TAGS = {
    "S1": re.compile(r"(?:^|;[ \t]*)await[ \t]+tool\.envoy_", re.M),
    "S2": re.compile(r"(?:^|;[ \t]*)[A-Za-z_][A-Za-z0-9_]*[ \t]*=[ \t]*await[ \t]+tool\.envoy_", re.M),
    "S3": re.compile(r"(?:^|;[ \t]*)print\([ \t]*await[ \t]+tool\.envoy_", re.M),
    "S4": re.compile(r"(?:^|;[ \t]*)print\([ \t]*\([ \t]*await[ \t]+tool\.envoy_", re.M),
    "dict read": re.compile(r"tool\.read\([ \t]*\{"),
    "keyword read": re.compile(r"tool\.read\([ \t]*dict\("),
}


def lexer_branches(row, spans):
    code, found = row["code"], set()
    for span in spans:
        text = code[span["start"]:span["end"]]
        if span["kind"] == "comment":
            if re.search(r"['\"]", text):
                found.add("quote in a comment")
            continue
        prefix = re.match(r"[A-Za-z]*", text).group(0)
        body = text[len(prefix):]
        triple = body[:3] in ("'''", '"""')
        if span["kind"] == "string":
            found.add("plain string with a prefix" if prefix else "plain string without a prefix")
            found.add("triple-quoted plain string" if triple else "one-quote plain string")
            if "#" in body:
                found.add("# in a string")
            continue
        found.add("formatted string")
        if triple:
            found.add("triple-quoted formatted string")
        depth, k = 0, 0
        while k < len(body):
            if depth == 0 and body[k:k + 2] in ("{{", "}}"):
                found.add("{{ or }} in a formatted string")
                k += 2
                continue
            depth += {"{": 1, "}": -1}.get(body[k], 0)
            if depth == 2:
                found.add("replacement field at depth 2")
            k += 1
    return found


LEXER_BRANCHES = [
    "plain string without a prefix",
    "plain string with a prefix",
    "formatted string",
    "one-quote plain string",
    "triple-quoted plain string",
    "triple-quoted formatted string",
    "{{ or }} in a formatted string",
    "replacement field at depth 2",
    "quote in a comment",
    "# in a string",
]


def counters(corpus, shadowed):
    c = {}
    for source in ("test", "diagnosis", "population-shape", "mutant", "review"):
        c[f"rows from {source}"] = sum(row["source"] == source for row in corpus)
    for rule in RULES:
        c[f"rows refused by {rule}"] = sum(row["expect"].get("refused") == rule for row in corpus)
    verdicts = [(row, verdict(row, VERSION)) for row in corpus]
    for tag, pattern in TEMPLATE_TAGS.items():
        reads = tag.endswith("read")
        tagged = [(row, v) for row, v in verdicts if pattern.search(row["code"]) and "refused" not in row["expect"] and (reads or row["expect"]["call"] is not None)]
        c[f"rows accepted with {tag}"] = len(tagged)
        if not reads:
            c[f"rows accepted with {tag} that ran without raising and made that call"] = sum(v == "call" for _, v in tagged)
    c["rows compared as a call"] = sum(v == "call" for _, v in verdicts)
    c["rows compared as null"] = sum(v == "null" for _, v in verdicts)
    c["rows whose run made a call"] = sum(isinstance((row["runs"].get(VERSION) or {}).get("ran"), dict) for row in corpus)
    c["rows run without raising"] = sum(row["runs"].get(VERSION) is not None and row["runs"][VERSION]["raised"] is None for row in corpus)
    c["rows run that raised"] = sum(row["runs"].get(VERSION) is not None and row["runs"][VERSION]["raised"] is not None for row in corpus)
    c["rows the shadow step rewrote"] = shadowed
    found = {}
    for row in corpus:
        spans = row["tokens"].get(VERSION)
        if spans is None or not NAME.search(row["code"]) or row["expect"].get("refused") in REFUSED_AT_STEPS_1_TO_3:
            continue
        for branch in lexer_branches(row, spans):
            found[branch] = found.get(branch, 0) + 1
    for branch in LEXER_BRANCHES:
        c[f"lexed rows with a {branch}"] = found.get(branch, 0)
    return c


def computed(corpus):
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        observed = list(pool.map(lambda row: observe(row["code"]) if runs_in_python(row) else (None, 0), corpus))
    with warnings.catch_warnings():
        warnings.simplefilter("ignore")
        return [(run, tokens(row["code"]), shadowed) for row, (run, shadowed) in zip(corpus, observed)]


def controls():
    run, _ = observe(CONTROL)
    if run["ran"] != {"op": "subscribe", "topics": ["a.b"]} or run["raised"] is not None:
        print(json.dumps({"control failed": run}))
        sys.exit(2)
    fault, _ = observe(FAULT)
    if judge(sub("a.b"), fault) != "wrong":
        print(json.dumps({"planted fault not caught": fault}))
        sys.exit(2)
    print(json.dumps({"control": "observed as its call", "planted fault": "found false"}))


def load():
    return json.loads(CORPUS.read_text(encoding="utf-8")) if CORPUS.exists() else []


def dump(corpus):
    def field(key, value):
        if key not in ("runs", "tokens"):
            return json.dumps(value)
        return "{\n" + ",\n".join(f"      {json.dumps(v)}: {json.dumps(x)}" for v, x in value.items()) + "\n    }"

    return "[\n" + ",\n".join("  {\n" + ",\n".join(f"    {json.dumps(k)}: {field(k, v)}" for k, v in row.items()) + "\n  }" for row in corpus) + "\n]\n"


DECLARED_FIELDS = ("source", "language", "code", "expect", "limit", "coverage")


def write():
    stored = {row["id"]: row for row in load()}
    corpus, wrong = [], []
    declared = rows()
    for row, (run, spans, _) in zip(declared, computed(declared)):
        old = stored.get(row["id"])
        same = old is not None and all(old.get(k) == row.get(k) for k in ("language", "code"))
        row["runs"] = {v: old["runs"][v] for v in VERSIONS if same and v in old["runs"] and v != VERSION}
        row["tokens"] = {v: old["tokens"][v] for v in VERSIONS if same and v in old["tokens"] and v != VERSION}
        row["runs"][VERSION], row["tokens"][VERSION] = run, spans
        row["runs"] = {v: row["runs"][v] for v in VERSIONS if v in row["runs"]}
        row["tokens"] = {v: row["tokens"][v] for v in VERSIONS if v in row["tokens"]}
        if all(v in row["runs"] for v in VERSIONS) and len({json.dumps(row["runs"][v], sort_keys=True) for v in VERSIONS}) > 1:
            row["version_dependent"] = True
        for v in row["runs"]:
            if verdict(row, v) in ("wrong", "limit not held"):
                wrong.append({"id": row["id"], "version": v, "expect": row["expect"], "run": row["runs"][v]})
        corpus.append(row)
    if wrong:
        for item in wrong:
            print(json.dumps({"declared answer false": item}))
        sys.exit(1)
    CORPUS.write_text(dump(corpus), encoding="utf-8")
    subprocess.run(["bunx", "@biomejs/biome@2.5.15", "format", "--write", str(CORPUS)], cwd=HERE, check=True)
    print(json.dumps({"python": VERSION, "rows": len(corpus)}))


def check():
    stored, differences, shadowed, pairs = {}, [], 0, []
    for row in load():
        if row["id"] in stored:
            differences.append({"id": row["id"], "more than once in the corpus": True})
        stored[row["id"]] = row
    for row in rows():
        old = stored.pop(row["id"], None)
        if old is None:
            differences.append({"id": row["id"], "missing from the corpus": True})
            continue
        for k in DECLARED_FIELDS:
            if old.get(k) != row.get(k):
                differences.append({"id": row["id"], "field": k, "corpus": old.get(k), "declared": row.get(k)})
        pairs.append((row, old))
    for id_ in stored:
        differences.append({"id": id_, "not declared": True})
    if differences:
        for item in differences:
            print(json.dumps({"difference": item}))
        print(json.dumps({"stopped": "the file's rows are not the declared rows, so no cell runs"}))
        sys.exit(1)
    controls()
    corpus = [old for _, old in pairs]
    for old, (run, spans, rewrote) in zip(corpus, computed([row for row, _ in pairs])):
        shadowed += rewrote > 0
        if old["runs"].get(VERSION, "absent") != run:
            differences.append({"id": old["id"], "field": f"runs.{VERSION}", "corpus": old["runs"].get(VERSION, "absent"), "now": run})
        if old["tokens"].get(VERSION, "absent") != spans:
            differences.append({"id": old["id"], "field": f"tokens.{VERSION}", "corpus": old["tokens"].get(VERSION, "absent"), "now": spans})
        if verdict(old, VERSION) in ("wrong", "limit not held"):
            differences.append({"id": old["id"], "declared answer false": old["runs"].get(VERSION)})
    for item in differences:
        print(json.dumps({"difference": item}))
    counts = counters(corpus, shadowed)
    exempt = sum(
        bool(NAME.search(row["code"]))
        and row["expect"].get("refused") not in REFUSED_AT_STEPS_1_TO_3
        and (row["runs"].get(VERSION) or {}).get("raised") in ("SyntaxError", "IndentationError")
        for row in corpus
    )
    print(json.dumps({"python": VERSION, "rows": len(corpus), "counters": counts}, indent=1))
    print(json.dumps({"information": "lexed rows exempt from span equality: the run raised SyntaxError or IndentationError", "rows": exempt}))
    if differences:
        sys.exit(1)
    if any(n == 0 for n in counts.values()):
        print(json.dumps({"UNKNOWN": [k for k, n in counts.items() if n == 0]}))
        sys.exit(3)


if __name__ == "__main__":
    mode = sys.argv[1] if len(sys.argv) > 1 else ""
    if mode == "write":
        write()
    elif mode == "check":
        check()
    else:
        sys.exit(__doc__)
