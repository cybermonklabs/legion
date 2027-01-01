"""Copy moto's runtime into OUT, with its interpreter as bin/python, and compile every module.

    python3.12 compile.py OUT PYTHON LIB_FILE...

PYTHON is the interpreter at bin/ of its tree; each LIB_FILE is below that tree's lib/. The
bytecode checks no source time or hash, so the runtime starts the same from runfiles of any age.
"""

import compileall
import py_compile
import shutil
import sys
from pathlib import Path

out, python, files = Path(sys.argv[1]), Path(sys.argv[2]), [Path(path) for path in sys.argv[3:]]
root = python.parent.parent
for source, target in [(python, out / "bin/python")] + [(path, out / path.relative_to(root)) for path in files]:
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(source, target)
if not compileall.compile_dir(out / "lib", quiet=1, force=True, stripdir=str(out),
                              invalidation_mode=py_compile.PycInvalidationMode.UNCHECKED_HASH):
    sys.exit("compile.py: a module of the runtime does not compile")
