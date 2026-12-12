#!/usr/bin/env python3
"""Pass the native --bazel argv/environment through; forward cancellation by pidfd.

launch replaces the action shell. The native executor remains the selector and
verdict reader. Its executable hook registers itself before execing the owning
Bash shell. No process may restrict the runner until launch acknowledges its
exact incarnation and ancestry under the unchanged native command transport.
Only that shell starts the measured Bazel client as its direct child.
"""
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import tempfile
import time

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent


def identity(pid):
    fields = Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()
    return {"pid": pid, "parent": int(fields[1]), "start_ticks": fields[19]}


def exited(descriptor):
    poller = select.poll()
    poller.register(descriptor, select.POLLIN)
    events = poller.poll(0)
    if any(mask & (select.POLLERR | select.POLLNVAL) for _, mask in events):
        raise RuntimeError("unreadable pidfd")
    return any(mask & (select.POLLIN | select.POLLHUP) for _, mask in events)


def send(descriptor, number):
    if not exited(descriptor):
        try:
            signal.pidfd_send_signal(descriptor, number, None, 0)
        except ProcessLookupError:
            pass


def hook(words):
    directory = Path(os.environ["PI_OWNERSHIP_RENDEZVOUS"])
    own = identity(os.getpid())
    with (directory / "bridge.identity.tmp").open("x") as handle:
        json.dump(own, handle)
    os.replace(directory / "bridge.identity.tmp", directory / "bridge.identity")
    for _ in range(200):
        if (directory / "cancel").exists():
            return 143
        if (directory / "bridge.go").exists():
            # No argv or environment is rebuilt here. Bash receives the actual
            # ordered native invocation, in commandEnvironment's environment.
            os.execvp("bash", ["bash", str(HERE / "pi-ownership-bazel.sh"), *words])
        if os.getppid() != own["parent"]:
            raise RuntimeError("native executor exited before hook acknowledgement")
        time.sleep(0.025)
    raise RuntimeError("native hook acknowledgement missing")


def launch(words):
    if words[:1] == ["--"]:
        words = words[1:]
    if not words:
        raise ValueError("launch requires the native executor command")
    cancelled = None

    def cancel(number, _frame):
        nonlocal cancelled
        if cancelled is None:
            cancelled = number

    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, cancel)
    out = Path(os.environ["PI_OWNERSHIP_OUT"]) / "ownership"
    out.mkdir(parents=True, exist_ok=True)
    receipt = {"schema": 1, "transport_only": True, "signals": [], "hook": None}
    # The private handshake contains process identities only. It is neither a
    # persisted environment dump nor another command/selection implementation.
    with tempfile.TemporaryDirectory(prefix="pi-own-", dir=os.environ["RUNNER_TEMP"]) as scratch:
        directory = Path(scratch)
        capture_only = (os.environ.get("GITHUB_EVENT_NAME") == "workflow_dispatch" and
                        os.environ.get("GITHUB_REF") == "refs/heads/scratch/infra-8856-control-observation-9a365d08")
        # Native stdout can include argv and arbitrary test diagnostics. The
        # capture exports typed case observations instead; private BEP stays native.
        native = subprocess.Popen(words, env=dict(os.environ, PI_OWNERSHIP_RENDEZVOUS=scratch),
                                  stdout=subprocess.DEVNULL if capture_only else None,
                                  stderr=subprocess.DEVNULL if capture_only else None)
        native_fd = os.pidfd_open(native.pid, 0)
        hook_fd = None
        forwarded = False
        try:
            receipt["native"] = identity(native.pid)
            while True:
                registration = directory / "bridge.identity"
                if hook_fd is None and registration.is_file():
                    recorded = json.loads(registration.read_text())
                    descriptor = os.pidfd_open(recorded["pid"], 0)
                    try:
                        if recorded != identity(recorded["pid"]) or exited(descriptor):
                            raise ValueError("hook incarnation differs from its pre-exec registration")
                        chain = [recorded]
                        parent = recorded["parent"]
                        # bazel run retains its native cwd/environment and may put
                        # bazelisk/Bazel above bazel-shards. Read only this known
                        # hook's parent chain, never search the machine for a name.
                        for _ in range(64):
                            if parent == native.pid:
                                break
                            if parent <= 1 or parent in {row["pid"] for row in chain}:
                                raise ValueError("hook has no live native transport ancestor")
                            ancestor = identity(parent)
                            chain.append(ancestor)
                            parent = ancestor["parent"]
                        if parent != native.pid or exited(native_fd) or exited(descriptor):
                            raise ValueError("hook is not owned by this native command transport")
                        receipt["hook_ancestry"] = [*chain, receipt["native"]]
                    except BaseException:
                        os.close(descriptor)
                        raise
                    hook_fd = descriptor
                    receipt["hook"] = recorded
                    if cancelled is None and native.poll() is None:
                        (directory / "bridge.go").touch(exist_ok=False)
                    else:
                        (directory / "cancel").touch(exist_ok=True)
                if cancelled is not None and not forwarded:
                    (directory / "cancel").touch(exist_ok=True)
                    if hook_fd is not None:
                        send(hook_fd, cancelled)
                        receipt["signals"].append({"recipient": "owning-shell", "signal": cancelled, "method": "pidfd"})
                    else:
                        # A later hook cannot pass the cancelled handshake. The
                        # executor itself is our unreaped, descriptor-bound child.
                        send(native_fd, cancelled)
                        receipt["signals"].append({"recipient": "native-executor-before-hook", "signal": cancelled, "method": "pidfd"})
                    forwarded = True
                status = native.poll()
                if status is not None:
                    if hook_fd is None or exited(hook_fd):
                        break
                    # An executor that exits early never abandons a registered
                    # owning shell or reopens its network without its EXIT trap.
                    if cancelled is None:
                        cancelled = signal.SIGTERM
                        forwarded = False
                time.sleep(0.025)
            receipt.update(native_status=status, cancellation_signal=cancelled,
                           hook_exited=hook_fd is not None and exited(hook_fd))
            no_hook = status == 0 and hook_fd is None
            if no_hook:
                receipt["incomplete_reason"] = "native executor ended without invoking the ownership hook"
            (out / "native-transport.json").write_text(json.dumps(receipt, indent=2) + "\n")
            if no_hook:
                print("pi-ownership-invocation: " + receipt["incomplete_reason"] + "; native transport incomplete",
                      file=sys.stderr)
                if cancelled is None:
                    return 2
            return 128 + cancelled if cancelled is not None else (128 - status if status < 0 else status)
        finally:
            # Never kill the owning shell: its trap must reap the exact client
            # and restore both firewall families before this step can finish.
            if hook_fd is not None:
                send(hook_fd, signal.SIGTERM)
                while not exited(hook_fd):
                    time.sleep(0.025)
                os.close(hook_fd)
            send(native_fd, signal.SIGTERM)
            native.wait()
            os.close(native_fd)


if __name__ == "__main__":
    try:
        sys.exit(launch(sys.argv[2:]) if sys.argv[1:2] == ["launch"] else hook(sys.argv[1:]))
    except (OSError, ValueError, KeyError, RuntimeError) as error:
        print(f"pi-ownership-invocation: {type(error).__name__}; native transport incomplete", file=sys.stderr)
        sys.exit(2)
