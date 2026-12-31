"""Run the fork's CI commands in a gVisor guest with its own Docker and Bazel state."""

from enum import StrEnum
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import secrets
import shutil
import subprocess
import sys
import tarfile
from time import monotonic


RUNTIME = "legion-runsc"
RELEASE = "20261231.0"
DIGEST = "ea2c99d0312d741d870e62ce0d4fdaf2de23b473a32056da5d4e40023ce3bc29abbb4295eafd3e1142f5c6ca83e98724870e890998160ec33ea0274fec526eb2"
IMAGE = "legion-fork-ci"
VOLUME = "legion-fork-ci"
NETWORK = "legion-fork-ci"
BRIDGE = "legion-fork-ci"
ONLINE = "legion-fork-prepare"
OFFLINE = "legion-fork-test"
HELPER = "/ci-fork.py"
ROOT = Path("/fork")
BASE = ROOT / "base"
SOURCE = BASE / ".worktrees/source"
STATE = ROOT / "run"
BEP = STATE / "bazel-bep"
TEST_SOCKET = Path("/run/legion-test-docker.sock")
RUNNER_ID = 2000
GUEST_KILL_GRACE = 5
DOCKERFILE = f"""FROM ubuntu@sha256:2cdbdced2e493da98397988c0b9d4da21e8d4e4294a9bda51ee17d2df95e246a
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \\
    ca-certificates curl git jq sudo iproute2 iptables docker.io openjdk-21-jre-headless \\
    python3-yaml build-essential locales xz-utils unzip zstd \\
    libasound2t64 libatk-bridge2.0-0t64 libgbm1 libgtk-3-0t64 libnss3 libxss1 \\
    && rm -rf /var/lib/apt/lists/* && groupadd --gid {RUNNER_ID} runner \\
    && useradd --uid {RUNNER_ID} --gid runner runner
"""
CONTEXT = ("GITHUB_EVENT_NAME", "GITHUB_REF", "GITHUB_BASE_REF", "GITHUB_REPOSITORY", "GITHUB_SHA",
           "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "PR_HEAD", "PR_NUMBER", "PR_BASE", "LEGION_FORK_SELECTION")


class WorkflowStep(StrEnum):
    FIND_BASE = "Find the comparison base"
    VERIFY_HELPERS = "Verify CI helper paths"
    ALPINE_MIRROR = "Verify the Alpine tools mirror"
    TOOLCHAIN = "Use the pull request build toolchain"
    STAGE_BASE = "Stage the base files used by sandboxed tests"
    INVENTORY = "Check test inventory against the comparison base"
    SELECT = "Select affected targets with bazel-diff"
    RELEASE_COMPARISON = "Release the comparison Bazel server"
    LOCATE_REPORTS = "Locate Bazel test reports"
    BUILD_AND_TEST = "Build and test"
    COLLECT_REPORTS = "Collect test reports"
    SLOW_CASES = "Check for slow test cases"


class SetupStep(StrEnum):
    INSTALL_BAZEL = "Install bazelisk and the Bazel .bazelversion names"
    INSTALL_GO = "Make the Go SDK Bazel uses the job's host go"
    EXPORT_GO = "Export the host go's caches and root for Bazel's no-sandbox tests"
    USER_NAMESPACES = "Allow linux-sandbox's user namespaces"


def call(*args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)


def capture(*args, **kwargs):
    return call(*args, stdout=subprocess.PIPE, text=True, **kwargs).stdout.strip()


def host_path(name):
    return Path(os.environ["RUNNER_TEMP"]) / name


def install_runtime():
    directory = host_path("legion-runsc")
    directory.mkdir()
    archive = directory / "gvisor.tar.zstd"
    call("curl", "-fsSL", "--max-time", "120", "-o", archive,
         f"https://storage.googleapis.com/gvisor/releases/release/{RELEASE}/x86_64/gvisor.tar.zstd")
    with archive.open("rb") as stream:
        if hashlib.file_digest(stream, "sha512").hexdigest() != DIGEST:
            raise RuntimeError("gVisor archive checksum mismatch")
    call("sudo", "install", "-d", "/usr/local/lib/legion-runsc")
    call("sudo", "tar", "--zstd", "-xf", archive, "-C", "/usr/local/lib/legion-runsc")
    runsc = "/usr/local/lib/legion-runsc/runsc"
    call(runsc, "--version")
    call("sudo", runsc, "install", "--runtime", RUNTIME, "--", "--net-raw", "--allow-packet-socket-write",
         "--in-sandbox-cgroup=v2", "--gvisor-marker-file")
    call("sudo", "systemctl", "restart", "docker")
    runtimes = capture("docker", "info", "--format", "{{json .Runtimes}}")
    if RUNTIME not in json.loads(runtimes):
        raise RuntimeError("Docker did not register runsc")


def network_setup():
    call("docker", "network", "create", "--opt", f"com.docker.network.bridge.name={BRIDGE}", NETWORK)
    call("sudo", "iptables", "-I", "INPUT", "-i", BRIDGE, "-j", "DROP")
    call("sudo", "ip6tables", "-I", "INPUT", "-i", BRIDGE, "-j", "DROP")
    call("sudo", "ip6tables", "-I", "FORWARD", "-i", BRIDGE, "-j", "DROP")
    for prefix in ("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
                   "172.16.0.0/12", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3"):
        call("sudo", "iptables", "-I", "DOCKER-USER", "-i", BRIDGE, "-d", prefix, "-j", "DROP")


def verify_runtime(container):
    runtime = capture("docker", "inspect", "--format", "{{.HostConfig.Runtime}}", container)
    if runtime != RUNTIME:
        raise RuntimeError(f"Expected runsc for {container}, got {runtime!r}")


def guest_exec(container, *command):
    verify_runtime(container)
    token = secrets.token_hex(32)
    print(f"::stop-commands::{token}", flush=True)
    try:
        call("docker", "exec", container, *command, stderr=subprocess.STDOUT)
    finally:
        print(f"\n::{token}::", flush=True)


def start_guest(container, network):
    command = ["docker", "create", "--name", container, "--runtime", RUNTIME, "--network", network,
               "--security-opt", "seccomp=unconfined", "--shm-size", "2g",
               "--mount", f"type=volume,source={VOLUME},target={ROOT},volume-nocopy",
               "--mount", f"type=bind,source={Path(__file__).resolve()},target={HELPER},readonly"]
    if container == ONLINE:
        command.extend(("--cap-drop", "NET_RAW", "--mount",
                        f"type=bind,source={host_path('legion-runsc/resolv.conf')},target=/etc/resolv.conf,readonly"))
        for key in CONTEXT:
            command.extend(("--env", f"{key}={os.environ[key]}"))
    else:
        command.extend(("--cap-add", "ALL"))
    call(*command, IMAGE, "sleep", "infinity")
    verify_runtime(container)
    call("docker", "start", container)
    guest_exec(container, "test", "-e", "/proc/gvisor/kernel_is_gvisor")
    if container == ONLINE:
        guest_exec(container, "chown", "runner:runner", ROOT)


def save_reports():
    host_path("ci-report-disk-reserve").unlink(missing_ok=True)
    verify_runtime(ONLINE)
    destination = host_path("fork-reports")
    destination.mkdir(exist_ok=True)
    remaining = shutil.disk_usage(destination).free
    with subprocess.Popen(["docker", "cp", f"{ONLINE}:{BEP}/.", "-"],
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as process:
        with tarfile.open(fileobj=process.stdout, mode="r|") as archive:
            for member in archive:
                path = PurePosixPath(member.name)
                if path.is_absolute() or ".." in path.parts or not member.isfile():
                    continue
                if not all(re.fullmatch(r"[\w.+=@-]+", component) for component in path.parts):
                    continue
                if member.size > remaining:
                    raise RuntimeError("Fork reports cannot fit on the runner")
                remaining -= member.size
                target = destination.joinpath(*path.parts)
                target.parent.mkdir(parents=True, exist_ok=True)
                with archive.extractfile(member) as source, target.open("xb") as output:
                    shutil.copyfileobj(source, output)
        if process.wait() != 0:
            raise RuntimeError("The sandbox did not provide Bazel reports")
    receipt = destination / "event.json"
    if not receipt.is_file() or not receipt.stat().st_size:
        raise RuntimeError("The runner received no fork comparison report")


def prepare():
    install_runtime()
    host_path("legion-runsc/resolv.conf").write_text("nameserver 1.1.1.1\nnameserver 8.8.8.8\n")
    call("docker", "build", "--tag", IMAGE, "-", input=DOCKERFILE, text=True)
    network_setup()
    call("docker", "volume", "create", VOLUME)
    start_guest(ONLINE, NETWORK)
    guest_exec(ONLINE, "runuser", "-u", "runner", "--preserve-environment", "--", "python3", "-I", HELPER, "guest-prepare")


def build_and_test():
    mode = os.environ["LEGION_FORK_SELECTION"]
    if mode not in ("required", "larger", "affected"):
        raise RuntimeError("Invalid test selection")
    selections = []
    if mode != "larger":
        selections.append(("affected.txt", ""))
    if mode != "affected":
        selections.append(("selected-tests.txt", mode))

    step_deadline = monotonic() + 60 * int(os.environ["LEGION_FORK_TIMEOUT_MINUTES"])
    report_deadline = step_deadline - 30
    bazel_deadline = report_deadline - 30
    container = ONLINE
    failure = None
    outside_bazel = False
    halted = False

    def record_failure(error, bazel):
        nonlocal failure, halted, outside_bazel
        status = error.returncode
        if bazel:
            outside_bazel |= status in (32, 33, 34, 36, 37, 38, 39, 45)
            halted = interrupted(status)
        if failure is None or (bazel and status == 124 and not outside_bazel):
            failure = error

    def bazel_seconds(command):
        remaining = max(0, int(bazel_deadline - monotonic()))
        if not remaining:
            print(f"::error::Bazel build budget expired before {command}.", file=sys.stderr)
            record_failure(subprocess.CalledProcessError(124, command), bazel=True)
        return remaining

    def run_guest(command, *args, bazel=False):
        argv = ("python3", "-I", HELPER, command, *args)
        if bazel:
            if halted or not (remaining := bazel_seconds(command)):
                return
            if command in ("guest-warm", "guest-test", "guest-build"):
                argv = ("env", f"LEGION_FORK_BAZEL_BUDGET={remaining}", *argv)
            else:
                argv = ("timeout", f"--kill-after={GUEST_KILL_GRACE}s", f"{remaining}s", *argv)
        try:
            guest_exec(container, "runuser", "-u", "runner", "--", *argv)
        except subprocess.CalledProcessError as error:
            record_failure(error, bazel)

    try:
        for selection, package_tests in selections:
            run_guest("guest-warm", selection, package_tests, bazel=True)
        run_guest("guest-shutdown", bazel=True)
        call("docker", "stop", "-t", "1", ONLINE)
        if not halted and bazel_seconds("starting the offline guest"):
            start_guest(OFFLINE, "none")
            container = OFFLINE
            if remaining := bazel_seconds("initializing test Docker"):
                guest_exec(container, "timeout", f"--kill-after={GUEST_KILL_GRACE}s", f"{remaining}s",
                           "python3", "-I", HELPER, "guest-test-docker")
            run_guest("guest-report", WorkflowStep.LOCATE_REPORTS, bazel=True)
            for selection, package_tests in selections:
                run_guest("guest-test", selection, package_tests, bazel=True)
                if selection == "affected.txt" and mode == "required":
                    run_guest("guest-save-affected")
            for step, limit in ((WorkflowStep.COLLECT_REPORTS, 240), (WorkflowStep.SLOW_CASES, 120)):
                remaining = int(report_deadline - monotonic()) - GUEST_KILL_GRACE
                if remaining <= 0:
                    print(f"::error::Fork report budget expired before {step}.", file=sys.stderr)
                    record_failure(subprocess.CalledProcessError(124, step), bazel=False)
                    break
                run_guest("guest-report", step, str(min(limit, remaining)))
            call("docker", "stop", "-t", "1", OFFLINE)
            if not halted and mode != "larger" and bazel_seconds("restarting the online guest"):
                call("docker", "start", ONLINE)
                container = ONLINE
                run_guest("guest-build", bazel=True)
                call("docker", "stop", "-t", "1", ONLINE)
        if failure is not None:
            raise failure
    except (OSError, subprocess.CalledProcessError, RuntimeError) as error:
        if failure is not None and failure is not error:
            raise failure from error
        raise


def interrupted(status):
    return status == 8 or status < 0 or status >= 124


def guest_environment():
    env = {"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME": str(ROOT / "home"),
           "CI": "true", "GITHUB_ACTIONS": "true", "GITHUB_WORKSPACE": str(BASE), "RUNNER_TEMP": str(STATE),
           "GITHUB_ENV": str(STATE / "env"), "GITHUB_PATH": str(STATE / "path"), "GITHUB_JOB": "ci",
           "BEP_DIR": str(BEP), "BAZEL_REPOSITORY_CACHE": str(STATE / "repo-cache"),
           "LEGION_NAME_FILES_DIR": str(STATE / "name-files"),
           "BAZELISK_SKIP_WRAPPER": "1", "LEGION_ONE_JOB": "true", "LEGION_PLAN_RESULT": "skipped",
           "LEGION_PART_RESULT": "skipped", "LEGION_RUN_BUILD_SERVICE": "false"}
    values = STATE / "context.json"
    if values.exists():
        env.update(json.loads(values.read_text()))
    else:
        context = {key: os.environ[key] for key in CONTEXT}
        values.write_text(json.dumps(context))
        env.update(context)
    env.update(line.split("=", 1) for line in (STATE / "env").read_text().splitlines())
    if TEST_SOCKET.is_socket():
        env.update(LEGION_TEST_DOCKER_HOST=f"unix://{TEST_SOCKET}", LEGION_TEST_NET_CGROUP="/legion-test")
    env["PATH"] = ":".join([*reversed((STATE / "path").read_text().splitlines()), env["PATH"]])
    return env


def load_steps(file, names, *path):
    import yaml
    node = yaml.safe_load(file.read_text())
    for key in path:
        node = node[key]
    scripts = {}
    for name in names:
        matches = [step.get("run") for step in node if step.get("name") == name]
        if len(matches) != 1 or not isinstance(matches[0], str) or not matches[0].strip():
            raise RuntimeError(f"Expected one executable step named {name!r} in {file}")
        scripts[name] = matches[0]
    return scripts


def bash(script, cwd=None, limit=None, **env):
    duration = ("timeout", f"--kill-after={GUEST_KILL_GRACE}s", f"{limit}s") if limit else ()
    call(*duration, "bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", script,
         cwd=SOURCE if cwd is None else cwd, env=guest_environment() | env)


def workflow_step(name, **env):
    steps = load_steps(BASE / ".github/workflows/ci.yaml", WorkflowStep, "jobs", "ci", "steps")
    bash(steps[name], **env)


def guest_prepare():
    STATE.mkdir()
    BEP.mkdir()
    (ROOT / "home").mkdir()
    for filename in ("env", "path"):
        (STATE / filename).touch()
    env = guest_environment()
    number, repository = env["PR_NUMBER"], env["GITHUB_REPOSITORY"]
    if not number.isdecimal() or env["GITHUB_REF"] != f"refs/pull/{number}/merge":
        raise RuntimeError("Expected the platform pull request merge ref")
    if not re.fullmatch(r"[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+", repository):
        raise RuntimeError("Invalid base repository identity")
    if any(not re.fullmatch(r"[a-f0-9]{40}", env[name]) for name in ("GITHUB_SHA", "PR_HEAD", "PR_BASE")):
        raise RuntimeError("Invalid platform revision")
    mode = env["LEGION_FORK_SELECTION"]
    if mode not in ("required", "larger", "affected"):
        raise RuntimeError("Invalid test selection")
    call("git", "init", "-q", SOURCE, env=env)
    call("git", "remote", "add", "origin", f"https://github.com/{repository}.git", cwd=SOURCE, env=env)
    call("git", "fetch", "--no-tags", "--depth=2", "origin", env["GITHUB_SHA"], cwd=SOURCE, env=env)
    first = capture("git", "rev-parse", f'{env["GITHUB_SHA"]}^1', cwd=SOURCE, env=env)
    call("git", "init", "-q", BASE, env=env)
    call("git", "remote", "add", "origin", f"https://github.com/{repository}.git", cwd=BASE, env=env)
    call("git", "fetch", "--no-tags", "--depth=1", "origin", first, cwd=BASE, env=env)
    call("git", "checkout", "--quiet", "--detach", first, cwd=BASE, env=env)
    call("git", "checkout", "--quiet", "--detach", env["GITHUB_SHA"], cwd=SOURCE, env=env)
    workflow_step(WorkflowStep.FIND_BASE, CI_MERGE="", CI_MERGE_BASE="", PR_BASE_REF=env["GITHUB_BASE_REF"])
    workflow_step(WorkflowStep.VERIFY_HELPERS)
    if mode != "larger":
        workflow_step(WorkflowStep.ALPINE_MIRROR)
    action = BASE / ".github/actions/setup-bazel/action.yml"
    scripts = load_steps(action, SetupStep, "runs", "steps")
    action_path = str(action.parent)
    bash(scripts[SetupStep.INSTALL_BAZEL], cwd=BASE, GITHUB_ACTION_PATH=action_path,
         WITH_BAZEL_DIFF="true")
    # Bazel's external repository symlinks and sandbox mounts must resolve in both guests.
    repository_cache = env["BAZEL_REPOSITORY_CACHE"]
    with (Path(env["HOME"]) / ".bazelrc").open("a") as rc:
        rc.write(f"common --repository_cache={repository_cache}\n"
                 f"common --repo_contents_cache={repository_cache}/contents\n")
    for name in (SetupStep.INSTALL_GO, SetupStep.EXPORT_GO, SetupStep.USER_NAMESPACES):
        bash(scripts[name], cwd=BASE, GITHUB_ACTION_PATH=action_path)
    workflow_step(WorkflowStep.TOOLCHAIN)
    workflow_step(WorkflowStep.STAGE_BASE)
    workflow_step(WorkflowStep.INVENTORY, limit=360,
                  LEGION_PACKAGE_TESTS="" if mode == "affected" else mode, LEGION_BUILD_SERVICE="false")
    if mode != "larger":
        workflow_step(WorkflowStep.SELECT, LEGION_PACKAGE_TESTS="", LEGION_BUILD_SERVICE="false")
        (STATE / "affected-targets.txt").rename(STATE / "affected.txt")
    if mode != "affected":
        workflow_step(WorkflowStep.SELECT, LEGION_PACKAGE_TESTS=mode, LEGION_BUILD_SERVICE="false")
        (STATE / "affected-targets.txt").rename(STATE / "selected-tests.txt")
    if guest_environment().get("LEGION_CI_COMPARISON"):
        workflow_step(WorkflowStep.RELEASE_COMPARISON, LEGION_SELECT_OUTCOME="success")
    use_proposed_go(scripts, action_path)


def use_proposed_go(scripts, action_path):
    env = guest_environment()
    if env.get("LEGION_BUILD_GO_VERSION"):
        bash("unset GOROOT\n" + scripts[SetupStep.INSTALL_GO], GITHUB_ACTION_PATH=action_path,
             GITHUB_WORKSPACE=str(SOURCE), PATH=f"{Path(env['BAZEL']).parent}:{env['PATH']}")
        bash(scripts[SetupStep.EXPORT_GO], GITHUB_ACTION_PATH=action_path)


def check_selection():
    env = guest_environment()
    if env.get("LEGION_SELECTION_COMPLETE") != env["TESTED_SHA"]:
        raise RuntimeError("Bazel did not complete fork target selection")
    return env


def guest_phase(phase, selection, package_tests=""):
    check_selection()
    shutil.copyfile(STATE / selection, STATE / "affected-targets.txt")
    workflow_step(WorkflowStep.BUILD_AND_TEST, LEGION_FORK_PHASE=phase, LEGION_PACKAGE_TESTS=package_tests,
                  LEGION_FORK_BAZEL_BUDGET=os.environ.get("LEGION_FORK_BAZEL_BUDGET", ""),
                  BUILD_SERVICE="", CI_DISK_FLOOR_PATH=str(ROOT))


def guest_warm(selection, package_tests):
    if (STATE / selection).stat().st_size:
        guest_phase("test-build", selection, package_tests)


def guest_shutdown():
    env = check_selection()
    call(env["BAZEL"], "shutdown", cwd=SOURCE, env=env)


def guest_build():
    (ROOT / "home/.bazelrc").write_bytes((STATE / "bazelrc.online").read_bytes())
    guest_phase("build", "affected.txt")
    if not (BEP / "build.json").stat().st_size:
        raise RuntimeError("Bazel did not provide affected build evidence")


def guest_test_docker():
    call("ip", "link", "add", "fork-sink", "type", "veth", "peer", "name", "fork-reject")
    call("ip", "addr", "add", "192.0.2.2/24", "dev", "fork-sink")
    call("ip", "link", "set", "fork-sink", "up")
    call("ip", "link", "set", "fork-reject", "up")
    call("ip", "route", "add", "default", "via", "192.0.2.1", "dev", "fork-sink")
    call("iptables-legacy", "-A", "OUTPUT", "-o", "fork-sink", "-p", "tcp", "-j", "REJECT", "--reject-with", "tcp-reset")
    call("iptables-legacy", "-A", "OUTPUT", "-o", "fork-sink", "-j", "REJECT")
    call("iptables-legacy", "-A", "FORWARD", "-o", "fork-sink", "-p", "tcp", "-j", "REJECT", "--reject-with", "tcp-reset")
    call("iptables-legacy", "-A", "FORWARD", "-o", "fork-sink", "-j", "REJECT")
    # Forward bridge traffic to the rejection rules inside this network-less guest.
    forwarding = Path("/proc/sys/net/ipv4/ip_forward")
    forwarding.write_text("1\n")
    ports = Path("/proc/sys/net/ipv4/ip_local_port_range").read_text().split()
    for program in ("iptables-legacy", "ip6tables-legacy"):
        call(program, "-A", "OUTPUT", "-o", "lo", "-p", "tcp", "--dport", ":".join(ports), "-j", "ACCEPT")
        call(program, "-A", "OUTPUT", "-o", "lo", "-p", "tcp", "-j", "REJECT", "--reject-with", "tcp-reset")
        call(program, "-A", "OUTPUT", "-o", "lo", "-j", "REJECT")
    cgroup_root = Path("/sys/fs/cgroup")
    if not os.access(cgroup_root, os.W_OK):
        call("mount", "-t", "cgroup2", "none", cgroup_root)
    if capture("stat", "-f", "-c", "%T", cgroup_root) != "cgroup2fs":
        raise RuntimeError("The sandbox has no cgroup v2 filesystem")
    cgroup = cgroup_root / "legion-test"
    cgroup.mkdir()
    if not os.access(cgroup / "cgroup.procs", os.W_OK):
        raise RuntimeError("The sandbox cannot move a test into its guest cgroup")
    os.chown(cgroup, RUNNER_ID, RUNNER_ID)
    os.chown(cgroup / "cgroup.procs", RUNNER_ID, RUNNER_ID)
    os.chown(cgroup_root / "cgroup.procs", RUNNER_ID, RUNNER_ID)
    rc = ROOT / "home/.bazelrc"
    (STATE / "bazelrc.online").write_bytes(rc.read_bytes())
    with (STATE / "dockerd.log").open("wb") as output:
        subprocess.Popen(["dockerd", "--iptables=false", "--ip6tables=false", "--ip-forward=false",
                          "--default-cgroupns-mode=host", "--exec-opt", "native.cgroupdriver=cgroupfs",
                          "--storage-driver=vfs", "--feature", "containerd-snapshotter=false",
                          "--group", "runner", "--host", f"unix://{TEST_SOCKET}",
                          "--data-root", str(ROOT / "docker")],
                         stdout=output, stderr=subprocess.STDOUT)
    call("timeout", "60s", "bash", "-c", 'until docker --host "$1" version >/dev/null 2>&1; do sleep 0.5; done',
         "bash", f"unix://{TEST_SOCKET}")
    call("runuser", "-u", "runner", "--", "docker", "--host", f"unix://{TEST_SOCKET}", "version")
    if forwarding.read_text().strip() != "1":
        raise RuntimeError("The guest cannot forward bridge packets to the rejection rules")
    with rc.open("a") as output:
        print(f"build --sandbox_writable_path={cgroup}", file=output)


def guest_test(selection, package_tests):
    guest_phase("test", selection, package_tests)
    if selection == "affected.txt" and not (BEP / "bep.json").stat().st_size:
        raise RuntimeError("Bazel did not provide affected test evidence")


def guest_save_affected():
    for name, saved in (("bep.json", "affected-tests.json"),
                        ("test-exec.binpb.zst", "affected-test-exec.binpb.zst")):
        if (BEP / name).is_file():
            (BEP / name).rename(BEP / saved)


def guest_report(name, seconds=0):
    step = WorkflowStep(name)
    events = BEP / "bep.json"
    affected = BEP / "affected-tests.json"
    use_affected = step != WorkflowStep.LOCATE_REPORTS and not events.exists() and affected.is_file()
    if use_affected:
        os.link(affected, events)
    try:
        workflow_step(step, limit=int(seconds), LEGION_TESTED_BUILD_SERVICE="false")
    finally:
        if use_affected:
            events.unlink(missing_ok=True)


if __name__ == "__main__":
    commands = {"prepare": prepare, "build-and-test": build_and_test, "save-reports": save_reports,
                "guest-prepare": guest_prepare,
                "guest-warm": guest_warm, "guest-shutdown": guest_shutdown, "guest-test-docker": guest_test_docker,
                "guest-test": guest_test, "guest-save-affected": guest_save_affected,
                "guest-report": guest_report, "guest-build": guest_build}
    try:
        commands[sys.argv[1]](*sys.argv[2:])
    except subprocess.CalledProcessError as error:
        print(error, file=sys.stderr)
        raise SystemExit(error.returncode if error.returncode > 0 else 128 - error.returncode) from None
