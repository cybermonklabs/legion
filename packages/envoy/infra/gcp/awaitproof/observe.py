#!/usr/bin/env python3
"""Record List/Watch history without deciding or waiting for a rollout."""

import argparse
import codecs
import datetime
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import time
import urllib.parse


NAMESPACE = "dispatch-await-proof"
# Each resource's namespaced list and watch endpoint, and the kind a list item omits.
RESOURCES = {
    "pods": (f"/api/v1/namespaces/{NAMESPACE}/pods", "Pod"),
    "replicasets": (f"/apis/apps/v1/namespaces/{NAMESPACE}/replicasets", "ReplicaSet"),
    "deployments": (f"/apis/apps/v1/namespaces/{NAMESPACE}/deployments", "Deployment"),
}


def record(stream, *, received_at=None, **fields):
    received = time.time_ns() if received_at is None else received_at
    fields["receivedAtUnixNano"] = received
    fields["receivedAtUTC"] = datetime.datetime.fromtimestamp(
        received / 1_000_000_000, datetime.timezone.utc
    ).isoformat(timespec="microseconds")
    stream.write(json.dumps(fields, separators=(",", ":")) + "\n")
    stream.flush()


def object_record(obj, kind=None):
    metadata = obj.get("metadata", {})
    spec = obj.get("spec", {})
    pod = spec.get("template", {}).get("spec", spec)
    status = obj.get("status", {})
    return {
        "kind": obj.get("kind", kind),
        "name": metadata.get("name"),
        "namespace": metadata.get("namespace"),
        "uid": metadata.get("uid"),
        "resourceVersion": metadata.get("resourceVersion"),
        "generation": metadata.get("generation"),
        "creationTimestamp": metadata.get("creationTimestamp"),
        "deletionTimestamp": metadata.get("deletionTimestamp"),
        "terminating": metadata.get("deletionTimestamp") is not None,
        "owners": metadata.get("ownerReferences", []),
        "images": [
            {"containerType": kind, "name": container.get("name"), "image": container.get("image")}
            for kind in ("containers", "initContainers")
            for container in pod.get(kind, [])
        ],
        "phase": status.get("phase"),
        "conditions": status.get("conditions", []),
        "observedGeneration": status.get("observedGeneration"),
        "replicas": status.get("replicas"),
        "updatedReplicas": status.get("updatedReplicas"),
        "readyReplicas": status.get("readyReplicas"),
        "availableReplicas": status.get("availableReplicas"),
        "containerStatuses": [
            {key: container.get(key) for key in ("name", "image", "imageID", "ready", "state")}
            for kind in ("containerStatuses", "initContainerStatuses")
            for container in status.get(kind, [])
        ],
        # Kubernetes ERROR events carry a Status, not a workload.
        "reason": obj.get("reason"),
        "message": obj.get("message"),
        "code": obj.get("code"),
    }


def identity(pid):
    # As in harness-pool.sh, field 22 follows the final ')' of the command name.
    stat = Path(f"/proc/{pid}/stat").read_text()
    return {"pid": pid, "startTicks": stat.rsplit(") ", 1)[1].split()[19]}


def save_identity(path, process):
    temporary = path.with_suffix(".tmp")
    temporary.write_text(json.dumps(identity(process.pid)) + "\n")
    temporary.replace(path)


def kubectl_raw(args, path, timeout):
    return [
        args.kubectl,
        "--kubeconfig", args.kubeconfig,
        "--context", args.context,
        f"--request-timeout={timeout}",
        "get", "--raw", path,
    ]


def start(args):
    args.directory.mkdir(parents=True, exist_ok=True)
    result = 0
    for resource, (path, kind) in RESOURCES.items():
        prefix = args.directory / resource
        with prefix.with_suffix(".stderr.log").open("w") as errors:
            listed = subprocess.run(
                kubectl_raw(args, path, "5s"),
                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=errors, check=False,
            )
            received = time.time_ns()
            with prefix.with_suffix(".jsonl").open("w") as history:
                if listed.returncode != 0:
                    record(history, received_at=received, event="LIST_ERROR", exitCode=listed.returncode)
                    result = 1
                    continue
                try:
                    snapshot = json.loads(listed.stdout)
                    version = snapshot["metadata"]["resourceVersion"]
                except (ValueError, KeyError, TypeError) as error:
                    record(history, received_at=received, event="LIST_ERROR", exitCode=0,
                           error=f"unreadable list: {error}")
                    result = 1
                    continue
                record(history, received_at=received, event="LIST", resourceVersion=version,
                       objects=[object_record(item, kind) for item in snapshot.get("items") or []])
                if not version:
                    # A watch without a version would replay the current state, not continue the List.
                    record(history, received_at=received, event="LIST_ERROR", exitCode=0,
                           error="the List carries no resourceVersion, so no watch follows it")
                    result = 1
                    continue
            process = subprocess.Popen(
                [sys.executable, str(Path(__file__).resolve()), "watch",
                 "--directory", str(args.directory), "--resource", resource,
                 "--resource-version", version, "--kubectl", args.kubectl,
                 "--kubeconfig", args.kubeconfig, "--context", args.context],
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=errors,
                start_new_session=True,
            )
            try:
                save_identity(prefix.with_suffix(".observer.json"), process)
            except BaseException:
                # Do not leave an observer running without its cleanup identity.
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
                raise
    return result


def watch(args):
    path, _kind = RESOURCES[args.resource]
    prefix = args.directory / args.resource
    process = None
    stopping = False

    def stop(_number, _frame):
        nonlocal stopping
        stopping = True
        if process is not None:
            try:
                process.terminate()
            except ProcessLookupError:
                pass

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    with prefix.with_suffix(".jsonl").open("a") as history:
        try:
            if stopping:
                return 0
            query = urllib.parse.urlencode({"watch": "true", "resourceVersion": args.resource_version})
            process = subprocess.Popen(
                kubectl_raw(args, f"{path}?{query}", "0"),
                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
            )
            save_identity(prefix.with_suffix(".kubectl.json"), process)
            if stopping:
                process.terminate()
            record(history, event="WATCH_STARTED", resourceVersion=args.resource_version,
                   observerPID=os.getpid(), kubectlPID=process.pid)
            decoder = json.JSONDecoder()
            utf8 = codecs.getincrementaldecoder("utf-8")()
            pending = ""
            while chunk := process.stdout.read1(65536):
                pending += utf8.decode(chunk)
                while pending.strip():
                    pending = pending.lstrip()
                    try:
                        event, end = decoder.raw_decode(pending)
                    except json.JSONDecodeError:
                        break
                    received = time.time_ns()
                    record(history, received_at=received, event=event.get("type"),
                           object=object_record(event["object"]))
                    pending = pending[end:]
            pending += utf8.decode(b"", final=True)
            if pending.strip():
                record(history, event="INCOMPLETE_EVENT", bytesRemaining=len(pending.encode()))
            status = process.wait()
            record(history, event="WATCH_EXIT", exitCode=status, requestedStop=stopping)
            return 0 if stopping else status
        finally:
            if process is not None:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()
                process.stdout.close()


def terminate(path, history):
    try:
        expected = json.loads(path.read_text())
    except FileNotFoundError:
        return
    pid = expected["pid"]
    try:
        descriptor = os.pidfd_open(pid)
    except ProcessLookupError:
        record(history, event="PROCESS_GONE", pid=pid)
        return
    try:
        try:
            actual = identity(pid)
        except FileNotFoundError:
            record(history, event="PROCESS_GONE", pid=pid)
            return
        if actual != expected:
            record(history, event="PID_REUSED", pid=pid)
            return
        try:
            record(history, event="SIGTERM", pid=pid)
            signal.pidfd_send_signal(descriptor, signal.SIGTERM)
            if not select.select([descriptor], [], [], 10)[0]:
                record(history, event="SIGKILL", pid=pid)
                signal.pidfd_send_signal(descriptor, signal.SIGKILL)
                if not select.select([descriptor], [], [], 5)[0]:
                    raise RuntimeError(f"observer process {pid} did not exit after SIGKILL")
            record(history, event="PROCESS_EXIT", pid=pid)
        except ProcessLookupError:
            record(history, event="PROCESS_GONE", pid=pid)
    finally:
        os.close(descriptor)


def stop(args):
    args.directory.mkdir(parents=True, exist_ok=True)
    result = 0
    with (args.directory / "stop.jsonl").open("a") as history:
        for resource in RESOURCES:
            prefix = args.directory / resource
            # The supervisor terminates and reaps its exact kubectl child while draining
            # decoded events. Also stop that child directly if its supervisor failed.
            for role in ("observer", "kubectl"):
                try:
                    terminate(prefix.with_suffix(f".{role}.json"), history)
                except (OSError, RuntimeError, ValueError) as error:
                    record(history, event="STOP_ERROR", resource=resource, role=role, error=str(error))
                    result = 1
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("start", "watch", "stop"))
    parser.add_argument("--directory", type=Path, required=True)
    parser.add_argument("--kubectl")
    parser.add_argument("--kubeconfig")
    parser.add_argument("--context")
    parser.add_argument("--resource", choices=RESOURCES)
    parser.add_argument("--resource-version")
    args = parser.parse_args()
    return {"start": start, "watch": watch, "stop": stop}[args.mode](args)


if __name__ == "__main__":
    sys.exit(main())
