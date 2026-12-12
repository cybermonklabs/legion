#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixture=${1:-${TEST_SRCDIR:-}/${LEGION_WITH_TOOLS_FIXTURE:-}}
if [ ! -x "$fixture" ]; then
  echo "usage: with-tools.test.sh <Bazel-built with_tools_fixture binary>" >&2
  exit 2
fi

python3 - "$script_dir" "$fixture" <<'PY'
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET

script_dir = Path(sys.argv[1]).resolve()
fixture = Path(sys.argv[2]).resolve()
with tempfile.TemporaryDirectory(prefix="with-tools-") as temporary:
    work = Path(temporary)
    runfiles = work / "runfiles with spaces"
    executable = runfiles / "_main/bazel/tools/test binary"
    executable.parent.mkdir(parents=True)
    executable.symlink_to(fixture)
    sampler = runfiles / "_main/.github/scripts/race_memory.py"
    sampler.parent.mkdir(parents=True)
    sampler.symlink_to(script_dir.parent.parent / ".github/scripts/race_memory.py")

    def run_case(name, limit=None, invalid_flag=False):
        directory = work / name
        directory.mkdir()
        (directory / "relative fixture").write_text("working directory input\n")
        release = directory / "release"
        xml = directory / "test result.xml"
        env = dict(os.environ)
        for variable in list(env):
            if variable.startswith("LEGION_TOOL_") or variable.startswith("LEGION_BUN_CHECKOUT_"):
                del env[variable]
        for variable in ("LEGION_RACE_MEMORY", "RACE_MEM_LIMIT_KB", "GO_TEST_RUN_FROM_BAZEL"):
            env.pop(variable, None)
        env.update(
            TEST_SRCDIR=str(runfiles),
            RUNFILES_DIR=str(runfiles),
            LEGION_WRAPPED_TEST="_main/bazel/tools/test binary",
            GO_TEST_WRAP_TESTV="1",
            WRAPPER_VALUE="environment with spaces",
            WRAPPER_EXPECTED_CWD=str(directory),
            WRAPPER_EXPECTED_XML=str(xml),
            WRAPPER_RELEASE=str(release),
            XML_OUTPUT_FILE=str(xml),
            RUNNER_TEMP=str(directory),
            TMPDIR=str(directory),
        )
        if limit is not None:
            env.update(
                LEGION_RACE_MEMORY="_main/.github/scripts/race_memory.py",
                RACE_MEM_LIMIT_KB=str(limit),
            )
        else:
            release.touch()
        args = ["-test.run=^TestWrapperContract$", "-wrapper-argument", "argument with spaces"]
        if invalid_flag:
            args.append("-not-a-valid-test-flag")
        command = ["bash", str(script_dir / "with-tools.sh"), *args]
        process = subprocess.Popen(
            command, cwd=directory, env=env, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        )
        lines = []
        sampled = False
        for line in process.stdout:
            lines.append(line)
            sample = re.search(r"^race memory: at .*VmRSS (\d+) kB.*tests running: TestWrapperContract\s*$", line)
            if sample and int(sample[1]) >= 32 * 1024:
                sampled = True
                release.touch()
        status = process.wait(timeout=10)
        process.stdout.close()
        output = "".join(lines)
        try:
            expected_status = 2 if invalid_flag else (1 if limit == 1 else 0)
            assert status == expected_status, f"exit {status}, want {expected_status}"
            if invalid_flag:
                assert "flag provided but not defined" in output, output
            else:
                cases = ET.parse(xml).findall(".//testcase")
                assert any(case.get("name") == "TestWrapperContract" for case in cases), cases
                assert not any(case.findall("failure") or case.findall("error") for case in cases), output
                if limit is not None:
                    assert sampled, "sampler never observed the real test holding 32 MiB"
                    assert f"the limit is {limit} kB" in output, output
                    assert ("passed the limit" in output) == (limit == 1), output
                else:
                    assert "race memory:" not in output, output
        except Exception:
            print(output, file=sys.stderr)
            raise
        print(f"PASS: {name}")

    run_case("direct args env workdir XML")
    run_case("sampled args env workdir XML", limit=8388608)
    run_case("successful binary rejected above low limit", limit=1)
    run_case("invalid binary flag keeps exit two", limit=8388608, invalid_flag=True)
PY
