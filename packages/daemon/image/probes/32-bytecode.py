"""The bytecode the gcloud and azure-cli trees ship, which a call reads rather than compiling.

/opt is read-only in a pod, so Python could not write bytecode there at run time, and the build
compiles both trees, as unchecked-hash .pyc files, which Python reads without looking at the
source. Bytecode Python rejects or cannot find costs a call the compile of every module it imports:
measured in a pod of 2 vCPU under gVisor, a `gcloud compute regions list` took 2.7-2.9 s of CPU
with its bytecode against 5.0-7.1 s without, and an `az rest` 1.0 s against 2.0 s. So one gcloud
call and one az call, each failing at its connection to a closed loopback port after loading its
modules, run as shipped and again with PYTHONPYCACHEPREFIX at an empty directory, where Python
finds no bytecode and compiles every module again; the shipped run's CPU must be at most 0.8 of the
recompiling run's, and each pair's ratio is printed. Each run takes a configuration directory of
its own, so each pays the same first-run setup, and gcloud reads a token from a file, so it calls
the endpoint without a login.
"""

import os
import resource
import subprocess
import sys
import tempfile

LIMIT = 0.8
CALLS = {
    "gcloud": ["gcloud", "compute", "regions", "list"],
    "az": ["az", "rest", "--method", "get", "--url", "http://127.0.0.1:1/"],
}

scratch = tempfile.mkdtemp()
token = os.path.join(scratch, "token")
with open(token, "w") as out:
    out.write("probe-token\n")


def cpu(command, prefix):
    """The CPU seconds of the command, which must fail at its connection, with its pycache prefix."""
    config = tempfile.mkdtemp(dir=scratch)
    env = dict(
        os.environ,
        TMPDIR=scratch,
        CLOUDSDK_CONFIG=os.path.join(config, "gcloud"),
        CLOUDSDK_CORE_PROJECT="probe-project",
        CLOUDSDK_AUTH_ACCESS_TOKEN_FILE=token,
        CLOUDSDK_CORE_DISABLE_PROMPTS="1",
        CLOUDSDK_API_ENDPOINT_OVERRIDES_COMPUTE="http://127.0.0.1:1/compute/v1/",
        AZURE_CONFIG_DIR=os.path.join(config, "azure"),
    )
    if prefix:
        env["PYTHONPYCACHEPREFIX"] = prefix
    before = resource.getrusage(resource.RUSAGE_CHILDREN)
    result = subprocess.run(command, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    after = resource.getrusage(resource.RUSAGE_CHILDREN)
    output = result.stdout.decode(errors="replace")
    how = "with PYTHONPYCACHEPREFIX empty" if prefix else "as shipped"
    if result.returncode == 0 or "Connection refused" not in output:
        sys.exit(f"bytecode: {' '.join(command)} {how} did not fail at its connection (exit {result.returncode}):\n{output}")
    return (after.ru_utime - before.ru_utime) + (after.ru_stime - before.ru_stime)


failed = []
for name, command in CALLS.items():
    shipped = cpu(command, None)
    recompiled = cpu(command, tempfile.mkdtemp(dir=scratch))
    ratio = shipped / recompiled
    print(f"bytecode: {name}: {shipped:.2f} s of CPU as shipped, {recompiled:.2f} s compiling every module again, ratio {ratio:.2f}")
    if ratio > LIMIT:
        failed.append(f"{name}'s ratio {ratio:.2f} is above {LIMIT}")
if failed:
    sys.exit("bytecode: the shipped bytecode does not spare the compile: " + "; ".join(failed))
