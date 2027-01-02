"""requests.py differ <before> <after>: the tests that differ and do not only poll, or whose result is another, one name a line; "." where a request names no test.
requests.py judge <before> <after> <again> <reached>: of these, the tests that differ between two runs before the move too and that the move does not reach; ends with 1 where one is no such test.
requests.py pick <requests.jsonl> <test>...: the requests of these tests.    requests.py refused <requests.jsonl> <folder>: a test with a refused write, and its code, which the source of the server names.    requests.py callers <folder>: three tests that call CreateThreadComment themselves."""
import glob, importlib.util, json, os, re, sys
spec = importlib.util.spec_from_file_location("compare", os.path.join(os.path.dirname(os.path.abspath(__file__)), "compare.py"))
compare = importlib.util.module_from_spec(spec); spec.loader.exec_module(compare)
def tests(one, two): return {test for test, (polls, _) in compare.differing(*([compare.read(run + "/requests.jsonl")] for run in (one, two))).items() if not polls}
def results(run): return dict(line.split()[:2] for line in open(run + "/tests"))
def turned(one, two): a, b = results(one), results(two); return {t for t in a if t in b and a[t] != b[t]}
what, *args = sys.argv[1:]
if what == "differ":
    for name in sorted(tests(*args) | turned(*args)): print(name or ".")
elif what == "judge":
    before, after, again, reached = args; self_, bad = tests(before, again) | turned(before, again), 0
    reached = {line.split()[1] for line in open(reached)}; ran = results(again)
    for name in sorted(tests(before, after) | turned(before, after)):
        fault = "the move reaches it" if name in reached else "it does not differ between two runs before the move" if name not in self_ or name and name not in ran else ""; bad |= bool(fault)
        print(f"DIFFERS, {fault}: {name}" if fault else f"differs between two runs before the move too, and the move does not reach it: {name or '(a request over a connection, which names no test)'}")
    sys.exit(1 if bad else 0)
elif what == "refused":
    source = "".join(open(name).read() for name in glob.glob(args[1] + "/**/*.go", recursive=True) if not name.endswith("_test.go"))
    lines = [json.loads(line) for line in open(args[0])]; seen = [(line["test"], line["refused"].split(" ", 1)[1]) for line in lines if line["test"] and line["method"] != "GET" and " " in line.get("refused", "")]
    print(*min(pair for pair in seen if f'"{pair[1]}"' in source))
elif what == "pick":
    for line in open(args[0]):
        if json.loads(line)["test"] in args[1:]: print(line, end="")
elif what == "whole":
    cut = args.index("--"); before, after = ([compare.read(name) for name in names] for names in (args[:cut], args[cut + 1:]))
    for test, (polls, found) in compare.differing(before, after).items():
        if not polls:
            for method, text, was, now in found: print(json.dumps([test, method, text[:20000], was, now]))
elif what == "callers":
    names = [m[1] for f in sorted(glob.glob(args[0] + "/*_test.go")) for m in re.finditer(r"^func (Test\w+)\(.*?^}", open(f).read(), re.M | re.S) if "apitest.CreateThreadComment(" in m[0]]
    print("\n".join(names[:3]))
