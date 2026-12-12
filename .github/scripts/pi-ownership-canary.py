#!/usr/bin/env python3
"""TCP-only outside-IP controls for the runner and a proof-only Docker canary.

No DNS, registry lookup or new image pin. A failed Docker launch is never a
successful blocked-network control. Every created container is removed by ID.
"""
import argparse
import ipaddress
import json
from pathlib import Path
import re
import socket
import subprocess
import sys
import time

ENDPOINTS = {4: "1.1.1.1", 6: "2606:4700:4700::1111"}
PORT = 443
PROBE_SCRIPT = ('status=0; timeout 5 bash -c \'exec 3<>"/dev/tcp/$1/$2"\' - "$1" "$2" || status=$?; '
                'printf "PIOWN_CONNECT_STATUS=%s\\n" "$status"')


def is_canary(value, image, image_record):
    """Match actual image, command, environment and resources, never a label alone."""
    config, host = value["Config"], value["HostConfig"]
    return (
        value["Image"] == image_record["Id"] and config["Image"] == image
        and config.get("Entrypoint") == ["bash"]
        and config.get("Cmd") in [
            ["-c", PROBE_SCRIPT, "-", address, str(PORT)] for address in ENDPOINTS.values()]
        and config.get("Env") == image_record["Config"].get("Env")
        and config.get("User") == "0:0" and not value.get("Mounts")
        and host["NetworkMode"] == "bridge" and host["NanoCpus"] == 250000000
        and host["Memory"] == 134217728 and host["ReadonlyRootfs"] is True
        and host.get("PidsLimit") == 32 and host.get("Privileged") is False
        and not host.get("Binds") and not host.get("Devices") and not host.get("CapAdd")
        and host.get("CapDrop") == ["ALL"] and not host.get("PidMode")
        and host.get("SecurityOpt") == ["no-new-privileges"]
        and (config.get("Labels") or {}).get("org.legion.pi-ownership") == "canary"
    )


def command(argv, seconds=20):
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=seconds)
        return {"argv": argv, "status": done.returncode, "stdout": done.stdout, "stderr": done.stderr}
    except subprocess.TimeoutExpired:
        return {"argv": argv, "status": 124, "stdout": "", "stderr": "command deadline expired"}


def local(family):
    address = ENDPOINTS[family]
    ipaddress.ip_address(address)
    row = {"mode": "local", "family": family, "endpoint": [address, PORT], "operation": "socket.connect", "timeout_seconds": 5}
    with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_STREAM) as connection:
        connection.settimeout(5)
        try:
            connection.connect((address, PORT))
            row.update(status=0, actual_peer=list(connection.getpeername()))
        except OSError as error:
            row.update(status=1, error_type=type(error).__name__, errno=error.errno)
    return row


def docker(family, image, phase, directory):
    address = ENDPOINTS[family]
    # The image is staged from rig.sh's source-owned judge-inputs, but runs no judge.
    argv = ["docker", "create", "--pull=never", "--network=bridge", "--cpus=0.25", "--memory=128m",
            "--user=0:0", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=32",
            "--label=org.legion.pi-ownership=canary", "--entrypoint=bash", image,
            "-c", PROBE_SCRIPT, "-", address, str(PORT)]
    row = {"mode": "docker-default-bridge", "family": family, "endpoint": [address, PORT], "create": command(argv)}
    if row["create"]["status"]:
        raise ValueError("Docker canary creation failed; not an egress control")
    container = row["create"]["stdout"].strip()
    if not re.fullmatch(r"[0-9a-f]{64}", container):
        raise ValueError("Docker returned no exact canary ID")
    # The shell's trap can also remove these exact IDs if this helper is cancelled.
    with (directory / "canary-ids.txt").open("a") as ids:
        ids.write(container + "\n")
    row["container_id"] = container
    try:
        # Retain exact-ID inspection before a fast probe can finish and remove it.
        deadline = time.monotonic() + 10
        while True:
            try:
                inspected = [json.loads(line) for line in (directory.parent / "docker-inventory.jsonl").read_text().splitlines()]
            except (OSError, ValueError):
                inspected = []
            if any(item.get("phase") == "create" and item.get("id") == container for item in inspected):
                break
            if time.monotonic() >= deadline:
                raise ValueError("canary create event has no exact-ID inspection")
            time.sleep(0.025)
        row["start"] = command(["docker", "start", "--attach", container], 15)
        matches = re.findall(r"^PIOWN_CONNECT_STATUS=([0-9]+)$", row["start"]["stdout"], re.M)
        if row["start"]["status"] or len(matches) != 1:
            raise ValueError("Docker canary did not complete its TCP probe")
        row["status"] = int(matches[0])
        if row["status"] not in (0, 1, 124):
            raise ValueError("Docker probe tool failed; not an egress control")
    finally:
        row["remove"] = command(["docker", "rm", "--force", "--volumes", container])
        (directory / f"{phase}-docker-v{family}.json").write_text(json.dumps(row, indent=2) + "\n")
        if row["remove"]["status"]:
            raise ValueError("canary cleanup failed")
    return row


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--phase", choices=("before", "during"), required=True)
    parser.add_argument("--image", required=True)
    parser.add_argument("--out", required=True)
    args = parser.parse_args()
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    result = {"phase": args.phase, "started_ns": time.time_ns(), "probes": [], "errors": []}
    try:
        if args.phase == "before":
            route = command(["ip", "-6", "route", "get", ENDPOINTS[6]])
            bridge = command(["docker", "network", "inspect", "bridge", "--format", "{{json .EnableIPv6}}"])
            if bridge["status"] or bridge["stdout"].strip() not in ("true", "false"):
                raise ValueError("Docker default bridge IPv6 surface is unreadable")
            result["ipv6_surface"] = {
                "host_route": route, "host_route_available": route["status"] == 0,
                "docker_bridge": bridge, "docker_ipv6_enabled": bridge["stdout"].strip() == "true",
                "absence_is_not_a_successful_control": True,
            }
        else:
            before = json.loads((out / "before.json").read_text())
            result["ipv6_surface"] = before["ipv6_surface"]
        for family in (4, 6):
            surface = result["ipv6_surface"]
            if family == 4 or surface["host_route_available"]:
                result["probes"].append(local(family))
            else:
                result["probes"].append({"mode": "local", "family": 6, "status": None, "surface": "no-ipv6-route-before-restriction"})
            if family == 4 or (surface["host_route_available"] and surface["docker_ipv6_enabled"]):
                result["probes"].append(docker(family, args.image, args.phase, out))
            else:
                result["probes"].append({"mode": "docker-default-bridge", "family": 6, "status": None,
                                          "surface": "no-host-ipv6-route-or-ipv6-disabled-on-default-bridge"})
        for probe in result["probes"]:
            if probe["status"] is None:
                continue
            if (probe["status"] == 0) != (args.phase == "before"):
                result["errors"].append(f"{probe['mode']}-v{probe['family']}: wrong {args.phase} control result")
    except (OSError, ValueError, KeyError) as error:
        result["errors"].append(str(error))
    result["ended_ns"] = time.time_ns()
    (out / f"{args.phase}.json").write_text(json.dumps(result, indent=2) + "\n")
    return 1 if result["errors"] else 0


if __name__ == "__main__":
    sys.exit(main())
