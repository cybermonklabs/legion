#!/usr/bin/env python3
"""Exercise the worker helper's failed-load cleanup, not image source selection.

The stage fixture avoids downloads. The Docker fixture leaves an owned tag before failing,
without an iidfile, so only the helper's cleanup can remove it.
"""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import textwrap
import unittest


HELPER = Path(__file__).absolute().with_name("build-worker-image.py")
DOCKERFILE = "packages/daemon/docker/worker.Dockerfile"


class FailedLoad(unittest.TestCase):
    def test_a_load_failure_without_an_iidfile_removes_its_tag(self):
        with tempfile.TemporaryDirectory(
            prefix="worker-image-cleanup.",
            dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
        ) as folder:
            root = Path(folder)
            source = root / "checkout"
            recipe = source / DOCKERFILE
            recipe.parent.mkdir(parents=True)
            recipe.write_text("FROM scratch\n")
            stage = source / ".github/scripts/nats-image-source.py"
            stage.parent.mkdir(parents=True)
            stage.write_text(textwrap.dedent("""\
                import shutil
                import sys
                if sys.argv[1] != "stage":
                    raise SystemExit(2)
                source = sys.argv[sys.argv.index("--source") + 1]
                dest = sys.argv[sys.argv.index("--dest") + 1]
                shutil.copytree(source, dest)
                """))
            bin_dir = root / "bin"
            bin_dir.mkdir()
            docker = bin_dir / "docker"
            docker.write_text(textwrap.dedent("""\
                #!/usr/bin/env python3
                import os
                from pathlib import Path
                import sys
                loaded = Path(os.environ["WORKER_TEST_LOADED_TAG"])
                if sys.argv[1:3] == ["buildx", "build"]:
                    loaded.write_text(sys.argv[sys.argv.index("--tag") + 1])
                    raise SystemExit(int(os.environ["WORKER_TEST_BUILD_EXIT"]))
                if sys.argv[1:3] == ["image", "rm"] and loaded.read_text() == sys.argv[3]:
                    loaded.unlink()
                    raise SystemExit(0)
                raise SystemExit(2)
                """))
            docker.chmod(0o755)
            for status in (1, 65):
                with self.subTest(build_exit=status):
                    evidence = root / f"evidence-{status}"
                    loaded = root / f"loaded-tag-{status}"
                    env = {
                        **os.environ,
                        "PATH": str(bin_dir) + os.pathsep + os.environ["PATH"],
                        "TMPDIR": str(root),
                        "TEST_UNDECLARED_OUTPUTS_DIR": str(evidence),
                        "NATS_IMAGE_SOURCE_JSON": "{}",
                        "WORKER_TEST_LOADED_TAG": str(loaded),
                        "WORKER_TEST_BUILD_EXIT": str(status),
                    }
                    result = subprocess.run(
                        [sys.executable, str(HELPER), "--file", DOCKERFILE],
                        cwd=source, env=env, capture_output=True, text=True,
                    )
                    self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                    self.assertFalse(loaded.exists())
                    self.assertFalse((evidence / "candidate/image.id").exists())
                    self.assertFalse((evidence / "candidate/build-metadata.json").exists())
                    self.assertFalse((evidence / "candidate/inspect").exists())
                    report = json.loads((evidence / "proof.json").read_text())
                    self.assertEqual(report["status"], "error")
                    self.assertEqual(report["exit_code"], 1)
                    self.assertEqual(report["cleanup"]["exit_code"], 0)


if __name__ == "__main__":
    unittest.main()
