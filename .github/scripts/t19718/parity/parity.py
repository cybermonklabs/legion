"""Tester19718 round 8: the head's replay_roots on each list of the corpus, compared with Go's results."""
import base64, importlib.util, json, os, sys, tempfile
script, corpus, go_out, out = sys.argv[1:5]
spec = importlib.util.spec_from_file_location("rollback", script)
rollback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rollback)
lists = [base64.b64decode(x) for x in json.load(open(corpus))]
go = json.load(open(go_out))
assert len(go) == len(lists), (len(go), len(lists))
rows, mismatches = [], 0
with tempfile.TemporaryDirectory() as tree:
    path = os.path.join(tree, rollback.REPLAY_PACKAGES)
    os.makedirs(os.path.dirname(path))
    for index, raw in enumerate(lists):
        with open(path, "wb") as file:
            file.write(raw)
        try:
            directory, packages = rollback.replay_roots(tree)
            py = dict(packages=[p.removeprefix("./") for p in packages], refused="")
        except (rollback.ClosureError, UnicodeError) as error:
            py = dict(packages=None, refused=f"{type(error).__name__}: {error}"[:300])
        g = go[index]
        g_acc, p_acc = not g["refused"], not py["refused"]
        same = (g_acc == p_acc) and (not g_acc or g["packages"] == py["packages"])
        mismatches += not same
        rows.append(dict(index=index, raw=base64.b64encode(raw).decode(), go=g, py=py, same=same))
json.dump(rows, open(out, "w"))
print(f"lists {len(lists)}, go accepts {sum(not r['go']['refused'] for r in rows)}, python accepts {sum(not r['py']['refused'] for r in rows)}, mismatches {mismatches}")
