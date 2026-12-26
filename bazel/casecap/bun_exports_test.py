"""The export resolver of casecap.bun_timeouts, held to Bun's own resolver.

The checker reads which `./` target a package export resolves to, for the timeout census. It does
this by hand (casecap.bun_timeouts.export_target), because Bun's resolver answers only for a file
that exists, so a manifest of the change base, whose targets this working tree does not hold,
could not be resolved by Bun at all. This test keeps the hand resolver honest: it generates
manifests of every export shape and compares the checker's answer to Bun's, asked of Bun itself
over a package whose targets it writes to disk.
"""
import json
import os
import random
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, "bazel")

from casecap.bun_timeouts import export_target  # noqa: E402

TARGETS = ("./x.js", "./y.js", "./z.js")
CONDITIONS = ("bun", "node", "node-addons", "import", "default", "types", "require", "browser",
              "module-sync", "worker", "development", "production")


def a_value(depth, random_):
    kinds = ["target", "null", "number", "bool", "nonrelative"]
    if depth > 0:
        kinds += ["object", "object", "array", "array"]
    kind = random_.choice(kinds)
    if kind == "target":
        return random_.choice(TARGETS)
    if kind == "null":
        return None
    if kind == "number":
        return random_.randint(0, 5)
    if kind == "bool":
        return random_.choice([True, False])
    if kind == "nonrelative":
        return random_.choice(["x.js", "/abs/x.js", "../up.js", ""])
    if kind == "array":
        return [a_value(depth - 1, random_) for _ in range(random_.randint(0, 3))]
    keys = random_.sample(CONDITIONS, random_.randint(0, 4))
    return {key: a_value(depth - 1, random_) for key in keys}


NAMED = [
    ("r38 a nested miss keeps the outer default", {"bun": {"types": "./y.js"}, "default": "./x.js"}),
    ("r38 an empty array blocks", []),
    ("r38 an empty array inside an array blocks", [[], "./x.js"]),
    ("r38 a nested empty object is a miss", {"bun": {}, "default": "./x.js"}),
    ("r37 a matched null blocks", {"node": None, "default": "./x.js"}),
    ("r37 a null first in a fallback array blocks", [None, "./x.js"]),
    ("r36 node is active", {"node": "./x.js", "default": "./y.js"}),
    ("r36 module-sync is not active", {"module-sync": "./x.js"}),
    ("r35 the declared order decides", {"default": "./x.js", "bun": "./y.js"}),
    ("a non-relative target blocks", ["x.js", "./x.js"]),
    ("a number in a fallback array blocks", [7, "./x.js"]),
    ("an inactive-only object is a miss", [{"types": "./y.js"}, "./x.js"]),
    ("a deep nest of conditions", {"bun": {"node": {"import": {"default": "./x.js"}}}}),
]


def bun_resolutions(exports_list, bun):
    root = tempfile.mkdtemp()
    modules = os.path.join(root, "node_modules")
    for number, exports in enumerate(exports_list):
        package = os.path.join(modules, f"probe{number}")
        os.makedirs(package, exist_ok=True)
        for target in TARGETS:
            with open(os.path.join(package, target[2:]), "w") as held:
                held.write(f"export const C = {target!r};\n")
        with open(os.path.join(package, "package.json"), "w") as manifest:
            json.dump({"name": f"probe{number}", "version": "1.0.0", "exports": {".": exports}}, manifest)
    script = (
        "const count = Number(process.argv[2]);\n"
        "const out = [];\n"
        "for (let i = 0; i < count; i++) {\n"
        "  try { out.push(Bun.resolveSync(`probe${i}`, process.cwd())); }\n"
        "  catch (error) { out.push(null); }\n"
        "}\n"
        "console.log(JSON.stringify(out));\n"
    )
    answer = subprocess.run([bun, "-e", script, "--", str(len(exports_list))], cwd=root,
                            capture_output=True, text=True, check=True)
    shutil.rmtree(root, ignore_errors=True)
    resolved = json.loads(answer.stdout.strip().splitlines()[-1])
    return [None if path is None else "./" + os.path.basename(path) for path in resolved]


class BunExportsTest(unittest.TestCase):
    def setUp(self):
        self.bun = os.environ.get("BUN_BINARY") or shutil.which("bun")
        if not self.bun:
            self.skipTest("no bun on PATH or in BUN_BINARY to resolve against")

    def differ(self, cases):
        exports = [value for _name, value in cases]
        theirs = bun_resolutions(exports, self.bun)
        wrong = []
        for (name, value), bun_said in zip(cases, theirs):
            mine = export_target(value)
            if mine != bun_said:
                wrong.append(f"{name}: this check {mine!r}, Bun {bun_said!r} :: {json.dumps(value)[:90]}")
        return wrong

    def test_named_shapes_resolve_as_bun_does(self):
        self.assertEqual(self.differ(NAMED), [])

    def test_generated_manifests_resolve_as_bun_does(self):
        random_ = random.Random(6759)
        cases = [(f"generated {number}", a_value(random_.randint(1, 4), random_)) for number in range(500)]
        self.assertEqual(self.differ(cases), [])


if __name__ == "__main__":
    unittest.main()
