#!/usr/bin/env python3
import argparse
import copy
import fcntl
import grp
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import pwd
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import time
import urllib.parse

HERE = Path(__file__).resolve().parent
HELPER = HERE.parent / "scripts" / "installed-dispatch.sh"
REPOSITORY = "ghcr.io/cybermonklabs/legion/envoy"
DATA_DIRECTORY = "/home/envoy/.local/share/dispatch"
GENERATION = "postgres://role_generation@postgres:5432/role_generation?sslmode=disable&passfile=/run/envoy/database/pgpass"
MACHINE_ISSUER = "machine=http://issuer:8080"
MACHINE_SOCKET = "machine=/run/envoy/issuer-public/issuer.sock"
ROLE_READER = "system:serviceaccount:envoy:role-service=machine"
ABSENT = "__single_node_absent__"
QUICK = 120
PULL = 1800
BRING_UP = 2460
VOLATILE = ("/run", "/dev/shm", "/tmp", "/var/tmp")

INSTALLER_SETTINGS = (
    "ENVOY_STATE_DIR", "ENVOY_UID", "ENVOY_GID", "ENVOY_DISPATCH_UID", "ENVOY_DISPATCH_GID",
    "ENVOY_DISPATCH_OPERATOR_UID", "ENVOY_PROJECT_AUTHORITY_GID", "ENVOY_ISSUER_PUBLIC_GID",
)
DIRECTORY_SETTINGS = {
    "ENVOY_SOCKET_DIR": "sessions",
    "DISPATCH_NATS_TOKEN_DIR": "private/dispatch-nats",
    "ENVOY_ACCOUNT_TOKEN_DIR": "private/dispatch-account",
    "DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR": "project-authority",
    "ENVOY_ISSUER_PUBLIC_SOCKET_DIR": "issuer-public",
}
OPERATOR_SETTINGS = (
    "ENVOY_PROJECT_ACCESS_MODE", "ENVOY_MACHINE_ID", "NATS_PORT", "ENVOY_BROKER_PORT", "ENVOY_LISTENER_PORT",
    "ENVOY_DISPATCH_PORT", "ENVOY_DISPATCH_DATA_VOLUME", "BROKER_NATS_LEGION_PROJECTS",
    "BROKER_NATS_LISTENER_MACHINE_IDS", "DATABASE_URL", "DISPATCH_LISTEN_HOST", "DISPATCH_PORT",
    "DISPATCH_SERVER_URL", "DISPATCH_AGENT_TOKEN", "NATS_URLS", "ENVOY_URL",
)
RECORDED_SETTINGS = INSTALLER_SETTINGS + tuple(DIRECTORY_SETTINGS) + OPERATOR_SETTINGS
PIN_SETTINGS = ("ENVOY_IMAGE_TAG", "ENVOY_DISPATCH_IMAGE_TAG", "ENVOY_DISPATCH_IMAGE_SCHEMA", "ENVOY_INSTALLATION_STATE")
AUTHORITY_SETTINGS = (
    "ENVOY_DISPATCH_DATA_VOLUME", "ENVOY_DISPATCH_IMAGE_TAG", "ENVOY_ROLE_PROJECT_ACCESS_URL",
    "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", "ENVOY_ROLE_PROJECT_ACCESS_SOCKET",
    "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL", "DISPATCH_PROJECT_VISIBILITY_SOCKET", "DISPATCH_OIDC_ISSUER_SOCKETS",
)
ADOPTION_SETTINGS = (
    "DISPATCH_OIDC_ISSUER", "DISPATCH_OIDC_AUDIENCE", "DISPATCH_PROJECT_VISIBILITY_READERS",
    "DISPATCH_PROJECT_VISIBILITY_SOCKET", "DISPATCH_OIDC_ISSUER_SOCKETS", "ENVOY_INSTALLATION_STATE",
)
FINISHED = (None, "resumed", "recovered-serving", "rolled-back")


class Refusal(Exception):
    pass


def child_environment(extra=None):
    kept = ("PATH", "HOME", "USER", "LOGNAME", "LANG", "TMPDIR", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
            "SSH_AUTH_SOCK", "PG_DUMP_IMAGE", "SCHEMA_READ_DEADLINE")
    environment = {name: value for name, value in os.environ.items() if name in kept or name.startswith(("DOCKER_", "LC_"))}
    environment.update(extra or {})
    return environment


def execute(command, *, data=None, extra=None, timeout=QUICK, capture=True):
    try:
        return subprocess.run(
            [str(word) for word in command], input=data, text=True, env=child_environment(extra), timeout=timeout,
            stdout=subprocess.PIPE if capture else sys.stderr, stderr=subprocess.PIPE if capture else None)
    except subprocess.TimeoutExpired as error:
        raise Refusal(f"{command[0]} {command[1]} did not end within {timeout} s") from error


def run(what, command, **options):
    result = execute(command, **options)
    if result.returncode:
        why = (result.stderr or "").strip()
        raise Refusal(f"{what} failed (exit {result.returncode})" + (f": {why}" if why else ""))
    return result.stdout or ""


def helper(what, *arguments, data=None, extra=None, timeout=QUICK):
    return run(what, ["bash", HELPER, *arguments], data=data, extra=extra, timeout=timeout)


def digest(value):
    return None if value is None else hashlib.sha256(value.encode()).hexdigest()


def replace_file(path, text, mode):
    path = Path(path)
    descriptor, staged = tempfile.mkstemp(prefix=".env.stage." if path.name == ".env" else f".{path.name}.", dir=path.parent)
    try:
        with os.fdopen(descriptor, "w", encoding="utf-8") as stream:
            os.fchmod(stream.fileno(), mode)
            stream.write(text)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(staged, path)
    except BaseException:
        os.unlink(staged)
        raise
    directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def write_json(path, value, mode=0o600):
    replace_file(path, json.dumps(value, indent=2, sort_keys=True) + "\n", mode)


def read_json(path):
    try:
        return json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError:
        return None


def write_settings(path, changes):
    path = Path(path)
    text = path.read_text(encoding="utf-8")
    assignment = re.compile(r"\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=")
    lines = []
    for line in text.splitlines():
        match = assignment.match(line)
        if not match or match[1] not in changes:
            lines.append(line)
    lines += [f"{name}={value}" for name, value in changes.items() if value is not None]
    updated = "\n".join(lines) + "\n"
    if updated != text:
        replace_file(path, updated, path.stat().st_mode & 0o777)


def compose(files, project, env_file=None):
    command = ["docker", "compose", "-p", project]
    if env_file:
        command += ["--env-file", env_file]
    for file in files:
        command += ["-f", file]
    return command


def resolve(files, project, env_file, extra=None):
    command = compose(files, project, env_file) + ["config", "--format", "json"]
    result = execute(command, extra=extra)
    if result.returncode:
        with tempfile.NamedTemporaryFile("w", encoding="utf-8") as errors:
            errors.write(result.stderr)
            errors.flush()
            shown = shlex.join(str(word) for word in command[:-2])
            why = helper("reading Compose's refusal", "compose-refusal", errors.name, result.returncode, shown)
        raise Refusal(f"Compose refused {', '.join(str(file) for file in files)}: {why}")
    return json.loads(result.stdout)


def read_settings(env_file, names):
    document = {"services": {"read": {"image": "scratch", "environment": {name: f"${{{name}-{ABSENT}}}" for name in names}}}}
    command = ["docker", "compose", "--project-directory", HERE, "-p", "single-node-read", "--env-file", env_file, "-f", "-", "config", "--format", "json"]
    result = execute(command, data=json.dumps(document))
    if result.returncode:
        raise Refusal(f"Compose could not read {env_file}; run `docker compose --env-file {env_file} -f {HERE}/single-node.compose.yml config` to see why")
    values = json.loads(result.stdout)["services"]["read"]["environment"]
    return {name: (value or "").replace("$$", "$") for name, value in values.items() if value != ABSENT}


def environment_of(service):
    return {name: str("" if value is None else value).replace("$$", "$") for name, value in (service.get("environment") or {}).items()}


def essence(service):
    return {
        "image": service.get("image"),
        "user": service.get("user"),
        "entrypoint": service.get("entrypoint"),
        "command": service.get("command"),
        "network_mode": service.get("network_mode"),
        "restart": service.get("restart"),
        "networks": sorted(service.get("networks") or {}),
        "group_add": sorted(str(group) for group in service.get("group_add") or []),
        "ports": sorted(f"{port.get('host_ip', '')}:{port.get('published', '')}:{port['target']}" for port in service.get("ports") or []),
        "volumes": sorted([volume["type"], volume.get("source") or "", volume["target"], str(bool(volume.get("read_only")))] for volume in service.get("volumes") or []),
    }


def difference(recorded, selected):
    for name in sorted(set(recorded["services"]) | set(selected["services"])):
        before, after = recorded["services"].get(name), selected["services"].get(name)
        if before is None or after is None:
            return f"the service {name}"
        old, new = environment_of(before), environment_of(after)
        for setting in sorted(set(old) | set(new)):
            if old.get(setting) != new.get(setting):
                return f"{name}'s setting {setting}"
        old, new = essence(before), essence(after)
        for field, value in old.items():
            if value != new[field]:
                return f"{name}'s {field}"
    for name in sorted(recorded.get("volumes") or {}):
        if recorded["volumes"][name].get("name") != (selected.get("volumes") or {}).get(name, {}).get("name"):
            return f"the volume {name}"
    return None


def only(config, keep):
    config = copy.deepcopy(config)
    config["services"] = {name: service for name, service in config["services"].items() if keep(name)}
    volumes = {volume.get("source") for service in config["services"].values() for volume in service.get("volumes") or [] if volume["type"] == "volume"}
    networks = {network for service in config["services"].values() for network in service.get("networks") or {}}
    config["volumes"] = {name: volume for name, volume in (config.get("volumes") or {}).items() if name in volumes}
    config["networks"] = {name: network for name, network in (config.get("networks") or {}).items() if name in networks}
    for service in config["services"].values():
        service.pop("build", None)
    return config


def with_dispatch(base, dispatch):
    config = copy.deepcopy(base)
    config["services"]["dispatch"] = copy.deepcopy(dispatch["services"]["dispatch"])
    config["volumes"] = {**(config.get("volumes") or {}), **(dispatch.get("volumes") or {})}
    return config


def image_selector(value):
    if not re.fullmatch(r"([0-9a-f]{40}|[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?)(@sha256:[0-9a-f]{64})?", value or ""):
        raise Refusal(f"the image tag {value or 'given as empty'} is neither a release version nor a full commit; an installation runs no latest, local or other tag that can move")
    return value


def selector_of(image):
    prefix = REPOSITORY + ":"
    if not image.startswith(prefix):
        raise Refusal(f"Dispatch runs {image}, which is no {REPOSITORY} image")
    return image[len(prefix):]


def port_floor():
    return int(run("reading net.ipv4.ip_unprivileged_port_start", ["cat", "/proc/sys/net/ipv4/ip_unprivileged_port_start"]))


def file_facts(paths):
    lines = run("reading the installation's paths", ["stat", "-c", "%u %g %a %F", "--", *paths]).splitlines()
    facts = []
    for path, line in zip(paths, lines, strict=True):
        uid, gid, mode, kind = line.split(" ", 3)
        facts.append((path, int(uid), int(gid), int(mode, 8), kind))
    return facts


def only_trusted_members(gid, trusted):
    try:
        members = {pwd.getpwnam(name).pw_uid for name in grp.getgrgid(gid).gr_mem}
    except KeyError:
        members = set()
    members |= {user.pw_uid for user in pwd.getpwall() if user.pw_gid == gid}
    return members <= trusted


def protected(path, trusted, kind="regular file"):
    path = Path(path)
    if not path.is_absolute() or Path(os.path.realpath(path)) != path:
        raise Refusal(f"{path} must be an absolute path that no symlink reaches")
    for volatile in VOLATILE:
        if path.is_relative_to(volatile):
            raise Refusal(f"{path} is under {volatile}, which the system empties")
    if not path.exists():
        raise Refusal(f"there is no {path}")
    writers = "root" if trusted == {0} else "root, the setup's user and the user who starts Dispatch"
    for entry, uid, gid, mode, found in file_facts([path, *path.parents]):
        if entry == path and not found.endswith(kind):
            raise Refusal(f"{path} is a {found}, not a {kind}")
        if (uid not in trusted and mode & 0o200) or mode & 0o002 or (mode & 0o020 and not only_trusted_members(gid, trusted)):
            raise Refusal(f"{entry}, which holds {path}, can be written by a user other than {writers}")
    return path


def database_name(address):
    parsed = urllib.parse.urlsplit(address)
    return parsed.hostname, parsed.port or 5432, parsed.path, parsed.username


def check_database(address, integrated):
    parsed = urllib.parse.urlsplit(address)
    if parsed.scheme not in ("postgres", "postgresql") or not parsed.hostname or not parsed.username or not parsed.password:
        raise Refusal("DATABASE_URL must name Dispatch's external Postgres database with a user and a password")
    host = parsed.hostname
    if integrated and (host in ("localhost", "::1", "postgres") or host.startswith("127.")):
        raise Refusal(f"DATABASE_URL names {host}: a Dispatch on the setup's network cannot reach the host's loopback, and the setup's own Postgres is not Dispatch's; name an address that a container reaches")


def with_entry(environment, setting, entry):
    entries = [part.strip() for part in environment.get(setting, "").split(",") if part.strip()]
    return ",".join(entries if entry in entries else [*entries, entry])


def service_identity(environment):
    issuers = environment.get("DISPATCH_OIDC_ISSUER", "").strip()
    if issuers and any("=" not in entry for entry in issuers.split(",")):
        raise Refusal("DISPATCH_OIDC_ISSUER is one unnamed issuer, whose callers a second, named issuer would shut out; give it a name in a change of its own first")
    if issuers and environment.get("DISPATCH_OIDC_AUDIENCE") != "envoy-dispatch":
        raise Refusal("DISPATCH_OIDC_AUDIENCE is another audience than envoy-dispatch, and Dispatch takes one: its existing callers must move first")
    for setting, entry in (("DISPATCH_OIDC_ISSUER", MACHINE_ISSUER), ("DISPATCH_OIDC_ISSUER_SOCKETS", MACHINE_SOCKET)):
        named = [part.strip() for part in environment.get(setting, "").split(",") if part.strip().startswith("machine=")]
        if named not in ([], [entry]):
            raise Refusal(f"{setting} already gives the name machine another value, which adoption does not replace")
    return {
        "DISPATCH_OIDC_ISSUER": with_entry(environment, "DISPATCH_OIDC_ISSUER", MACHINE_ISSUER),
        "DISPATCH_OIDC_ISSUER_SOCKETS": with_entry(environment, "DISPATCH_OIDC_ISSUER_SOCKETS", MACHINE_SOCKET),
        "DISPATCH_PROJECT_VISIBILITY_READERS": with_entry(environment, "DISPATCH_PROJECT_VISIBILITY_READERS", ROLE_READER),
    }


def browser_of(environment):
    publication = environment.get("ENVOY_INSTALLATION_PUBLICATION")
    host, port = publication.rsplit(":", 1) if publication else (environment.get("DISPATCH_LISTEN_HOST", ""), environment.get("DISPATCH_PORT", ""))
    if not re.fullmatch(r"[1-9][0-9]{0,4}", port):
        raise Refusal(f"Dispatch's port {port!r} is no port")
    return host, int(port)


def on_tailnet(address):
    return address in ipaddress.ip_network("100.64.0.0/10" if address.version == 4 else "fd7a:115c:a1e0::/48")


def reached_privately(listens, origin):
    if not (listens.is_loopback or on_tailnet(listens)):
        return False
    try:
        address = ipaddress.ip_address(origin)
    except ValueError:
        short = re.fullmatch(r"[a-z][a-z0-9-]*", origin)
        return origin == "localhost" or origin.endswith(".ts.net") or bool(short and on_tailnet(listens))
    return address.is_loopback or on_tailnet(address)


def check_ingress(environment):
    host, port = browser_of(environment)
    origin = urllib.parse.urlsplit(environment.get("DISPATCH_SERVER_URL", ""))
    if origin.scheme not in ("http", "https") or not origin.hostname:
        raise Refusal("DISPATCH_SERVER_URL names no browser origin")
    try:
        listens = ipaddress.ip_address(host)
    except ValueError as error:
        raise Refusal(f"Dispatch listens on {host or 'every address'}, and an installation keeps only one named address") from error
    if listens.is_unspecified:
        raise Refusal(f"Dispatch listens on every address ({host}), and an installation keeps only one named address")
    if origin.scheme != "https" and not reached_privately(listens, origin.hostname):
        raise Refusal(f"Dispatch's browser address {host}:{port} or its origin {origin.hostname} is open to other hosts with no TLS and no tailnet; an installation does not keep it")
    return host, port


def check_preserved(original, adopted):
    old, new = environment_of(original["services"]["dispatch"]), environment_of(adopted["services"]["dispatch"])
    changed = [name for name in sorted(set(old) | set(new)) if name not in ADOPTION_SETTINGS and old.get(name) != new.get(name)]
    if changed:
        raise Refusal(f"adoption would change Dispatch's {', '.join(changed)}, and it keeps every setting but its own; make the files given resolve the same whatever image and installation they name")


def local_address(host, port):
    return f"http://[{host}]:{port}" if ":" in host else f"http://{host}:{port}"


class Installation:
    def __init__(self, arguments):
        self.arguments = arguments
        recorded = read_json(arguments.state_file) if arguments.state_file else None
        if arguments.state_file and not recorded:
            raise Refusal(f"there is no installation {arguments.state_file}")
        self.env_file = Path(recorded["env_file"] if recorded else arguments.env_file)
        self.project = recorded["project"] if recorded else arguments.project
        if not self.env_file.is_absolute() or not self.env_file.is_file():
            raise Refusal(f"--env-file must name the setup's env file by its absolute path, and {self.env_file} is not one")
        self.read_env_file()
        missing = [name for name in INSTALLER_SETTINGS + tuple(DIRECTORY_SETTINGS) if not self.settings.get(name)]
        if missing:
            raise Refusal(f"{self.env_file} sets no {', '.join(missing)}; run sudo single-node-install.sh first")
        self.operator = int(self.settings["ENVOY_DISPATCH_OPERATOR_UID"])
        if os.getuid() != self.operator:
            raise Refusal(f"run this as the user who starts Dispatch (uid {self.operator}), whom single-node-install.sh was given")
        self.trusted = {0, int(self.settings["ENVOY_UID"]), self.operator}
        self.directory = Path(self.settings["ENVOY_STATE_DIR"]) / "installation"
        self.check_directories()
        for path, kind in ((HERE, "directory"), (HELPER.parent, "directory"), (self.env_file, "regular file")):
            protected(path, self.trusted, kind)
        self.locks = {}
        self.lock(self.directory, "another single-node.sh")
        self.state_file = self.directory / "state.json"
        self.guard_file = self.directory / "guard" / "guard.json"
        self.state = read_json(self.state_file)
        self.journal = read_json(self.directory / "journal.json") or {}

    def read_env_file(self):
        self.settings = read_settings(self.env_file, RECORDED_SETTINGS + PIN_SETTINGS + AUTHORITY_SETTINGS)

    def lock(self, directory, holder):
        directory = os.path.realpath(directory)
        if directory in self.locks:
            return
        descriptor = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
        try:
            fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            print(f"single-node: waiting for {holder}, which holds the lock on {directory}", file=sys.stderr)
            fcntl.flock(descriptor, fcntl.LOCK_EX)
        self.locks[directory] = descriptor

    def check_directories(self):
        state = Path(self.settings["ENVOY_STATE_DIR"])
        protected(state, self.trusted, "directory")
        for name, relative in DIRECTORY_SETTINGS.items():
            if self.settings[name] != str(state / relative):
                raise Refusal(f"{name} is {self.settings[name]}, and this installation's is {state / relative}")
        setup, image = int(self.settings["ENVOY_UID"]), int(self.settings["ENVOY_DISPATCH_UID"])
        setup_gid, authority_gid = int(self.settings["ENVOY_GID"]), int(self.settings["ENVOY_PROJECT_AUTHORITY_GID"])
        issuer_gid, image_gid = int(self.settings["ENVOY_ISSUER_PUBLIC_GID"]), int(self.settings["ENVOY_DISPATCH_GID"])
        wanted = {
            "": (0, 0, 0o711), "sessions": (setup, None, 0o2750), "private": (setup, None, 0o750),
            "private/dispatch-nats": (setup, setup_gid, 0o755), "private/dispatch-account": (setup, setup_gid, 0o755),
            "project-authority": (image, authority_gid, 0o2750), "issuer-public": (setup, issuer_gid, 0o2750),
            "installation": (self.operator, None, 0o700), "installation/guard": (self.operator, image_gid, 0o2750),
        }
        members = {"private": {setup, self.operator}, "project-authority": {setup}, "issuer-public": {setup}}
        for relative, (path, uid, gid, mode, kind) in zip(wanted, file_facts([state / relative for relative in wanted]), strict=True):
            owner, group, bits = wanted[relative]
            if kind != "directory" or uid != owner or mode != bits or gid != (gid if group is None else group):
                raise Refusal(f"{path} is a {kind} of uid {uid}, gid {gid} and mode {mode:o}, which single-node-install.sh did not make; run sudo single-node-install.sh again")
            if relative in members and not only_trusted_members(gid, members[relative]):
                raise Refusal(f"the group of {path} has a member that single-node-install.sh did not add; run sudo single-node-install.sh again")
        filesystem = run("reading the state directory's file system", ["stat", "-f", "-c", "%T", "--", state]).strip()
        if filesystem in ("tmpfs", "ramfs"):
            raise Refusal(f"{state} is on a {filesystem}, which a reboot empties")

    def note(self, **changes):
        self.journal = {**self.journal, **changes}
        write_json(self.directory / "journal.json", self.journal)

    def record(self, phase, **changes):
        self.note(**changes, phase=phase)
        print(f"single-node: {phase}", flush=True)

    def file(self, name, config):
        path = self.directory / name
        write_json(path, config)
        return path

    def mode(self):
        mode = self.settings.get("ENVOY_PROJECT_ACCESS_MODE", "public")
        if mode not in ("public", "named-only"):
            raise Refusal(f"ENVOY_PROJECT_ACCESS_MODE is {mode or 'empty'}; it is public or named-only, and public when it is not set")
        given = [name for name in AUTHORITY_SETTINGS if self.settings.get(name)]
        if mode == "named-only" and given:
            raise Refusal(f"ENVOY_PROJECT_ACCESS_MODE=named-only takes no project authority, and {self.env_file} sets {', '.join(given)}")
        return mode

    def inputs(self):
        return {name: digest(self.settings.get(name)) for name in RECORDED_SETTINGS}

    def overrides(self):
        given = self.arguments.override_file or (self.state or {}).get("overrides", [])
        return [str(protected(path, self.trusted)) for path in given]

    def setup_config(self, topology, overrides, tags=None):
        files = [HERE / "single-node.compose.yml"]
        if topology == "named-only":
            files.append(HERE / "single-node.named-only.compose.yml")
        if topology == "integrated":
            files.append(HERE / "single-node.dispatch.compose.yml")
        if topology == "host":
            files.append(HERE / "single-node.host-authority.compose.yml")
        config = resolve([*files, *overrides], self.project, self.env_file, tags)
        services = config["services"]
        if topology == "named-only":
            role_env = environment_of(services["role-service"])
            supplied = sorted(
                name for name in role_env
                if name.startswith("ENVOY_ROLE_PROJECT_ACCESS_") and name != "ENVOY_ROLE_PROJECT_ACCESS_MODE"
            )
            if "dispatch" in services or supplied:
                raise Refusal(f"ENVOY_PROJECT_ACCESS_MODE=named-only takes no project authority, and the files given add {', '.join(supplied) or 'a Dispatch'}")
            if role_env.get("ENVOY_ROLE_PROJECT_ACCESS_MODE") != "named-only":
                raise Refusal("ENVOY_PROJECT_ACCESS_MODE=named-only requires role-service ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only")
        if services["broker"]["image"] != services["provision"]["image"]:
            raise Refusal("broker and provisioning resolve to different release images")
        image_selector(selector_of(services["broker"]["image"]))
        floor = port_floor()
        for name, service in services.items():
            if service.get("build"):
                raise Refusal(f"{name} would be built from a checkout; an installation runs published images")
            for port in service.get("ports") or []:
                bind, published = port.get("host_ip", ""), int(port.get("published") or 0)
                if name not in ("nats", "broker", "listener", "dispatch") or bind != "127.0.0.1" or not 0 < published < floor:
                    raise Refusal(f"{name} publishes {bind or 'every address'}:{published}; the setup publishes only the hub, the auth service, the listener and a new Dispatch, on 127.0.0.1 and below net.ipv4.ip_unprivileged_port_start ({floor})")
        return config

    def host_dispatch_config(self, files, env_file, project, selector, volume):
        original = resolve(files, project, env_file, {"ENVOY_INSTALLATION_STATE": ""})
        environment = environment_of(original["services"]["dispatch"])
        extra = {name: self.settings[name] for name in ("ENVOY_STATE_DIR", "DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR", "ENVOY_ISSUER_PUBLIC_SOCKET_DIR")}
        extra.update(service_identity(environment), ENVOY_IMAGE_TAG=selector, ENVOY_DISPATCH_IMAGE_TAG=selector, ENVOY_DISPATCH_DATA_VOLUME=volume, ENVOY_INSTALLATION_STATE=str(self.state_file))
        config = only(resolve([*files, HERE / "single-node.host-dispatch.compose.yml"], project, env_file, extra), lambda name: name == "dispatch")
        service = config["services"]["dispatch"]
        if service.get("network_mode") != "host" or service.get("ports") or service.get("networks"):
            raise Refusal("the adopted Dispatch must stay on the host's network alone")
        service["group_add"] = sorted({self.settings["ENVOY_ISSUER_PUBLIC_GID"], *(str(group) for group in service.get("group_add") or [])})
        check_preserved(original, config)
        self.check_dispatch(config, volume)
        return config

    def check_dispatch(self, config, volume):
        service = config["services"]["dispatch"]
        mounts = {mount["target"]: mount for mount in service.get("volumes") or []}
        data = mounts.get(DATA_DIRECTORY, {})
        named = (config["volumes"].get(data.get("source")) or {}) if data.get("type") == "volume" else {}
        if named.get("name") != volume or not named.get("external"):
            raise Refusal(f"the selected composition keeps Dispatch's data in {named.get('name') or data.get('source')}, and its identity is in the volume {volume}")
        for target, name in (("/run/dispatch-nats", "DISPATCH_NATS_TOKEN_DIR"), ("/run/envoy-listener", "ENVOY_ACCOUNT_TOKEN_DIR")):
            if mounts.get(target, {}).get("source") != self.settings[name]:
                raise Refusal(f"Dispatch reads {target} from {mounts.get(target, {}).get('source')}, and the setup's issuer writes {self.settings[name]}")
        helper("the check of Dispatch's token directories", "token-check", data=json.dumps(config))

    def container(self, project):
        found = run("reading Dispatch's container", ["docker", "ps", "-q", "--no-trunc", "--filter", f"label=com.docker.compose.project={project}", "--filter", "label=com.docker.compose.service=dispatch", "--filter", "label=com.docker.compose.oneoff=False"]).split()
        if len(found) > 1:
            raise Refusal(f"the project {project} runs {len(found)} Dispatch containers")
        return found[0] if found else None

    def database_client(self, config):
        service = config["services"]["dispatch"]
        network = "host" if service.get("network_mode") == "host" else config["networks"]["envoy"]["name"]
        return {"data": environment_of(service)["DATABASE_URL"] + "\n", "extra": {"PG_CLIENT_NETWORK": network}}

    def schema(self, config):
        return helper("reading Dispatch's applied migrations", "schema", timeout=QUICK * 2, **self.database_client(config)).strip()

    def dump(self, config):
        path = self.directory / f"pre-{time.time_ns()}.dump"
        client = self.database_client(config)
        descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, "wb") as stream:
            result = subprocess.run(["bash", str(HELPER), "dump"], input=client["data"].encode(), stdout=stream, env=child_environment(client["extra"]))
            os.fsync(stream.fileno())
        if result.returncode or path.stat().st_size == 0:
            path.unlink()
            raise Refusal("the dump of Dispatch's database failed")
        for old in sorted(self.directory.glob("pre-*.dump"))[:-10]:
            old.unlink()
        return str(path)

    def have_image(self, image):
        if execute(["docker", "image", "inspect", image]).returncode:
            run(f"pulling {image}", ["docker", "pull", "-q", image], timeout=PULL)

    def in_dispatch(self, config, project, *arguments):
        path = self.file("probe.compose.json", config)
        command = compose([path], project) + ["run", "--rm", "-T", "--no-deps", "--entrypoint", "envoy-infra", "dispatch", "single-node", "dispatch-guard", *arguments]
        return run(f"the image's check ({arguments[0]})", command)

    def measure(self, config, project, approved, empty_database=False):
        guard = json.loads(self.in_dispatch(config, project, "record"))
        guard.update(browser_approved=approved, host_port_floor=port_floor(), allow_empty_database=empty_database)
        write_json(self.guard_file.with_name("candidate.json"), guard, 0o640)
        self.in_dispatch(config, project, "check", "--state", "/run/envoy/installation/candidate.json")
        return guard

    def check_running(self, config):
        environment = environment_of(config["services"]["dispatch"])
        host, port = browser_of(environment)
        address = local_address(host, port)
        helper("Dispatch's health check", "health", address, timeout=QUICK * 3)
        if not environment.get("DISPATCH_SIGNIN_ISSUER"):
            return
        origin = environment["DISPATCH_SERVER_URL"].rstrip("/")
        for base in dict.fromkeys((address, origin)):
            redirect = helper("the read of Dispatch's sign-in", "sign-in", origin, base).strip()
            if redirect != origin + "/auth/callback":
                raise Refusal(f"Dispatch's sign-in through {base} returns to {redirect or 'nowhere'}, not to {origin}/auth/callback")

    def start_dispatch(self, config, project):
        path = self.file("dispatch.start.json", config)
        run("starting Dispatch", compose([path], project) + ["up", "-d", "--no-build", "--no-deps", "dispatch"], timeout=PULL, capture=False)

    def stop_dispatch(self, config, project):
        path = self.file("dispatch.start.json", config)
        run("stopping Dispatch", compose([path], project) + ["stop", "dispatch"], capture=False)
        if self.container(project):
            raise Refusal("Dispatch still runs after its stop")

    def lost_authority(self, config):
        volume = config["volumes"]["postgres-data"]["name"]
        return execute(["docker", "volume", "inspect", volume]).returncode != 0

    def bring_up(self, config, fresh=False):
        retained = self.arguments.retained_generation
        if retained is None and not fresh and self.lost_authority(config):
            raise Refusal("the setup has no generation authority, and Dispatch's retained state can hold higher generations: give --retained-generation the highest one that any retained destination recorded (0 only when none did)")
        path = self.file("base.start.json", config)
        command = compose([path], self.project)
        up = ["up", "-d", "--no-build", "--wait"]
        run("starting the auth service, the hub and the issuer", command + [*up, "broker"], timeout=BRING_UP, capture=False)
        generation = command + ["run", "--rm", "-T", "--no-deps", "--entrypoint", "envoy-infra", "provision", "roles", "generation"]
        if retained is not None:
            run("creating the generation authority", generation + ["advance", "--object", GENERATION, "--recovery-id", f"single-node-{time.time_ns()}", "--create-at", retained + 1])
        if retained is not None or not fresh:
            held = json.loads(run("reading the generation authority", generation + ["show", "--object", GENERATION]))["generation"]
            if held < (retained or 0):
                raise Refusal(f"the generation authority holds {held}, below the retained generation {retained}; raise it with `roles generation advance` before anything serves")
        for name in ("rendered.conf", "nats.conf"):
            if execute(command + ["exec", "-T", "nats", "cmp", "-s", f"/etc/envoy-hub/{name}", f"/run/envoy-hub-applied/{name}"]).returncode:
                run("restarting the hub on its new configuration", command + ["restart", "nats"], capture=False)
                run("waiting for the hub", command + [*up, "--no-deps", "nats"], timeout=PULL, capture=False)
                break
        run("provisioning, and starting the role service", command + [*up, "role-service"], timeout=BRING_UP, capture=False)
        run("starting the listener", command + [*up, "listener"], timeout=PULL, capture=False)

    def updater(self):
        unit = self.arguments.updater_unit or (self.state or {}).get("updater", {}).get("unit", "")
        if not unit:
            return {"unit": "", "scope": "", "enabled": False, "active": False}
        for scope in ("--user", "--system"):
            shown = execute(["systemctl", scope, "show", unit, "-p", "LoadState", "-p", "ActiveState", "-p", "UnitFileState", "-p", "MainPID", "-p", "ExecStart", "-p", "Environment"])
            facts = dict(line.split("=", 1) for line in shown.stdout.splitlines() if "=" in line)
            if shown.returncode == 0 and facts.get("LoadState") == "loaded":
                self.updater_facts = facts
                return {"unit": unit, "scope": scope, "enabled": facts.get("UnitFileState") == "enabled", "active": facts.get("ActiveState") in ("active", "activating")}
        raise Refusal(f"there is no unit {unit}")

    def check_updater(self, updater, env_file):
        if not updater["unit"]:
            return
        started = re.search(r"argv\[\]=(.*?) ;", self.updater_facts.get("ExecStart", ""))
        script = next((word for word in shlex.split(started[1]) if Path(word).name == "autodeploy.sh"), None) if started else None
        if not script:
            raise Refusal(f"the unit {updater['unit']} runs no autodeploy.sh, so nothing says that it would keep to the installation's checks")
        if self.updater_facts.get("MainPID", "0") != "0":
            pairs = Path("/proc", self.updater_facts["MainPID"], "environ").read_text(encoding="utf-8").split("\0")
        else:
            pairs = shlex.split(self.updater_facts.get("Environment", ""))
        environment = dict(pair.split("=", 1) for pair in pairs if "=" in pair)
        answer = execute(["bash", script, "--installation-env"], extra=environment)
        if answer.returncode or os.path.realpath(answer.stdout.strip()) != os.path.realpath(env_file):
            raise Refusal(f"the updater {script} cannot follow this installation: it is older than this release or reads another env file than {env_file}; update its checkout and its COMPOSE_DIR first")

    def set_updater(self, updater, action):
        if updater["unit"] and updater["active"]:
            run(f"{action} {updater['unit']}", ["systemctl", updater["scope"], action, updater["unit"]], capture=False)

    def quiesce(self, env_file):
        self.lock(Path(env_file).parent, "a deployment in flight")
        if self.arguments.from_updater:
            return
        self.set_updater(self.journal["intended_updater"], "stop")
        for pid in execute(["pgrep", "-u", str(os.getuid()), "-f", r"(^|[ /])autodeploy\.sh( |$)"]).stdout.split():
            try:
                environment = dict(pair.split("=", 1) for pair in Path("/proc", pid, "environ").read_text(encoding="utf-8").split("\0") if "=" in pair)
            except (FileNotFoundError, ProcessLookupError):
                continue
            checkout = environment.get("REPO")
            directory = environment.get("COMPOSE_DIR") or (checkout and f"{checkout}/packages/envoy/deploy/compose")
            if not directory or os.path.realpath(directory) == os.path.realpath(Path(env_file).parent):
                raise Refusal(f"an autodeploy.sh (pid {pid}) still runs for this Dispatch; name its unit with --updater-unit, or stop it")

    def check_writable(self, env_file):
        if not os.access(Path(env_file).parent, os.W_OK):
            raise Refusal(f"the user who starts Dispatch cannot write {Path(env_file).parent}, where single-node.sh keeps the image pins in {Path(env_file).name}; give that user the directory (sudo chown {pwd.getpwuid(self.operator).pw_name} {Path(env_file).parent})")

    def unfinished_updater(self):
        return self.journal.get("intended_updater") if self.journal.get("phase") not in FINISHED else None

    def begin(self, action, env_file, project, fallback):
        self.check_writable(env_file)
        updater = self.updater()
        self.check_updater(updater, env_file)
        updater = self.unfinished_updater() or updater
        self.journal = {name: value for name, value in self.journal.items() if name == "base_begun"}
        self.record("saved", action=action, project=project, env_file=str(env_file), intended_updater=updater, fallback=fallback)
        try:
            self.quiesce(env_file)
            self.apply_settings({str(env_file): {"ENVOY_INSTALLATION_STATE": str(self.state_file)}})
            self.record("paused")
        except BaseException:
            self.abandon()
            raise

    def apply_settings(self, changes):
        for path, settings in changes.items():
            write_settings(path, settings)

    def apply(self, outcome):
        for name in ("base", "dispatch"):
            if outcome.get(name):
                self.file(f"{name}.compose.json", outcome[name])
        if outcome.get("guard"):
            write_json(self.guard_file, outcome["guard"], 0o640)
        if outcome["state"]:
            write_json(self.state_file, outcome["state"])
        self.apply_settings(outcome["settings"])
        self.state = outcome["state"]

    def restore_base(self):
        base = self.journal["fallback"].get("base")
        if not self.journal.get("base_started") or not base:
            return
        try:
            self.bring_up(only(base, lambda name: name != "dispatch"))
        except Refusal as error:
            print(f"single-node: warning: the setup's services did not go back to their previous settings: {error}; run start", file=sys.stderr)

    def abandon(self):
        self.apply_settings(self.journal["fallback"]["settings"])
        self.restore_base()
        self.set_updater(self.journal["intended_updater"], "start")
        self.record("recovered-serving")

    def commit(self):
        self.apply(self.journal["next"])
        self.set_updater(self.journal["intended_updater"], "start")
        self.record("resumed")

    def replace(self):
        project, following = self.journal["project"], self.journal["next"]
        config = following["dispatch"]
        try:
            self.stop_dispatch(config, project)
            self.record("stopped")
            write_json(self.guard_file, following["guard"], 0o640)
            self.start_dispatch(config, project)
            self.check_running(config)
            schema = self.schema(config)
        except BaseException as error:
            print(f"single-node: the replacement failed: {error}", file=sys.stderr)
            self.roll_back()
            raise
        selector = selector_of(config["services"]["dispatch"]["image"])
        following["state"].update(dispatch_schema=schema, dispatch_image=selector)
        settings = following["settings"][self.journal["env_file"]]
        if following["state"]["dispatch_pin"]:
            settings["ENVOY_DISPATCH_IMAGE_SCHEMA"] = f"{selector}:{schema}"
        self.record("committed", next=following)
        self.commit()

    def roll_back(self):
        journal = self.journal
        previous, project = journal["previous"], journal["project"]
        reason = "Dispatch's stop could not be confirmed"
        try:
            self.stop_dispatch(previous["config"], project)
            reason = "the applied migrations could not be read"
            schema = self.schema(previous["config"])
            reason = f"the applied migrations changed from {previous['schema']} to {schema}"
            if schema == previous["schema"]:
                reason = "the previous Dispatch did not become healthy"
                if journal["fallback"].get("guard"):
                    write_json(self.guard_file, journal["fallback"]["guard"], 0o640)
                held = execute(["docker", "image", "inspect", "--format", "{{.Id}}", previous["image"]]).stdout.strip()
                config = copy.deepcopy(previous["config"])
                if held != previous["image_id"]:
                    config["services"]["dispatch"]["image"] = previous["image_id"]
                self.start_dispatch(config, project)
                self.check_running(config)
                reason = None
        except Refusal as error:
            reason = f"{reason}: {error}"
        if reason:
            self.record("forward-recovery")
            raise Refusal(f"{reason}. Dispatch's previous image {previous['image']} is not started over it, the updater stays paused, and the dump {previous['dump']} is not restored. Go forward with `recover --image-tag <an image that holds the applied migrations>`, or run recover again once the cause is gone")
        self.apply(journal["fallback"])
        self.restore_base()
        self.set_updater(journal["intended_updater"], "start")
        self.record("rolled-back")

    def previous(self, container, config):
        inspected = json.loads(run("reading Dispatch's container", ["docker", "inspect", container]))[0]
        return {
            "image": config["services"]["dispatch"]["image"], "image_id": inspected["Image"],
            "config": config, "schema": self.schema(config), "dump": self.dump(config),
        }

    def settle(self, action):
        phase = self.journal.get("phase")
        if phase in FINISHED or (phase == "installing" and action == "install") or (phase == "upgrading" and action == "upgrade"):
            return
        if phase == "installing":
            raise Refusal("the first installation did not finish; run install again")
        if phase == "upgrading":
            raise Refusal(f"the upgrade to {self.journal['release']} did not finish; run upgrade --image-tag {self.journal['release']} again")
        if self.arguments.from_updater:
            raise Refusal(f"a change of this installation is unfinished ({phase}); run single-node.sh recover")
        self.recover()
        self.read_env_file()

    def recover(self):
        phase = self.journal.get("phase")
        if phase in FINISHED:
            print("single-node: nothing to recover")
            return
        if phase in ("installing", "upgrading"):
            self.settle("recover")
        self.quiesce(self.journal["env_file"])
        self.apply_settings({self.journal["env_file"]: {"ENVOY_INSTALLATION_STATE": str(self.state_file)}})
        if phase == "committed":
            self.commit()
        elif phase in ("saved", "paused", "prepared") and self.container(self.journal["project"]):
            self.abandon()
        elif phase in ("saved", "paused"):
            raise Refusal("Dispatch stopped by itself before this change touched it; start it the way it was started, then run recover again")
        elif self.arguments.image_tag:
            self.go_forward(image_selector(self.arguments.image_tag))
        else:
            self.roll_back()

    def go_forward(self, selector):
        following, project = self.journal["next"], self.journal["project"]
        config, state = following["dispatch"], following["state"]
        if self.journal["action"] == "adopt":
            self.check_approval(project, environment_of(config["services"]["dispatch"]), selector)
        config["services"]["dispatch"]["image"] = f"{REPOSITORY}:{selector}"
        self.have_image(config["services"]["dispatch"]["image"])
        following["guard"] = self.measure(config, project, state["topology"] == "host")
        state["dispatch_pin"] = selector
        following["settings"][self.journal["env_file"]]["ENVOY_DISPATCH_IMAGE_TAG"] = selector
        self.record("prepared", next=following)
        self.replace()

    def check_approval(self, project, environment, selector):
        if not self.arguments.approval_file:
            raise Refusal("adoption keeps a browser address that the setup did not choose: a person approves it with --approval-file")
        approval = json.loads(protected(self.arguments.approval_file, {0}).read_text(encoding="utf-8"))
        host, port = check_ingress(environment)
        actual = {"installation": project, "browser_host": host, "browser_port": port, "image": selector}
        wrong = [name for name, value in actual.items() if approval.get(name) != value]
        if wrong:
            raise Refusal(f"the explicit approval must match this Dispatch exactly, and it differs in {', '.join(wrong)}: {json.dumps(actual)}")

    def installed(self):
        if not self.state:
            raise Refusal("there is no committed installation; run install, or adopt for a Dispatch that this machine already runs")
        return self.state

    def selected(self, state, overrides, release=None, selector=None):
        topology = state["topology"]
        tags = {"ENVOY_IMAGE_TAG": release, "ENVOY_DISPATCH_IMAGE_TAG": selector if topology == "integrated" else None}
        config = self.setup_config(topology, overrides, {name: value for name, value in tags.items() if value is not None})
        base, dispatch = only(config, lambda name: name != "dispatch"), None
        if topology == "integrated":
            dispatch = only(config, lambda name: name == "dispatch")
            self.check_dispatch(dispatch, state["data_volume"])
        return base, dispatch

    def selected_host_dispatch(self, state, selector):
        env_file = protected(state["dispatch_env_file"], self.trusted)
        files = [protected(path, self.trusted) for path in state["dispatch_files"]]
        return self.host_dispatch_config(files, env_file, state["dispatch_project"], selector, state["data_volume"])

    def base_file(self, state, base, dispatch):
        return with_dispatch(base, dispatch) if state["topology"] == "integrated" else base

    def new_state(self, topology, base, overrides, updater):
        return {
            "version": 1, "committed": True, "project": self.project, "mode": "named-only" if topology == "named-only" else "public",
            "topology": topology, "release": selector_of(base["services"]["broker"]["image"]), "release_dir": str(HERE),
            "env_file": str(self.env_file), "inputs": self.inputs(), "overrides": overrides,
            "base_config": str(self.directory / "base.compose.json"), "updater": updater,
        }

    def dispatch_state(self, config, **facts):
        environment = environment_of(config["services"]["dispatch"])
        host, port = browser_of(environment)
        return {
            "dispatch_config": str(self.directory / "dispatch.compose.json"), "dispatch_image": selector_of(config["services"]["dispatch"]["image"]),
            "browser_host": host, "browser_port": port, "server_url": environment["DISPATCH_SERVER_URL"], **facts,
        }

    def setup_identity(self, config):
        volumes = sorted(volume["name"] for volume in config["volumes"].values() if not volume.get("external"))
        return {"project": self.project, "env_file": str(self.env_file), "volumes": volumes}

    def check_unrecorded(self, config, begun):
        listed = run("reading the project's containers", [
            "docker", "ps", "-a", "--filter", f"label=com.docker.compose.project={self.project}",
            "--format", '{{.ID}} {{.Label "com.docker.compose.project.config_files"}}'])
        containers = [line for line in listed.splitlines() if Path(line.partition(" ")[2]).parent != self.directory]
        existing = set(run("reading Docker's volumes", ["docker", "volume", "ls", "-q"]).split())
        held = [] if begun else [name for name in self.setup_identity(config)["volumes"] if name in existing]
        if not held and not containers:
            return
        raise Refusal(f"the project {self.project} has {len(containers)} containers that single-node.sh did not start and the volumes {', '.join(held) or 'none'}, and no installation record describes them, as with the earlier one-machine setup that had no authentication. {self.arguments.action} takes over none of them and has changed nothing; give this installation another --project, or remove that setup first")

    def install(self):
        if self.state:
            raise Refusal(f"{self.state_file} records an installation; use start, upgrade or adopt")
        topology = "named-only" if self.mode() == "named-only" else "integrated"
        overrides = self.overrides()
        config = self.setup_config(topology, overrides)
        base = only(config, lambda name: name != "dispatch")
        volume, address = self.settings.get("ENVOY_DISPATCH_DATA_VOLUME", ""), self.settings.get("DATABASE_URL")
        beginning = {"action": "install", "setup": self.setup_identity(config), "topology": topology}
        if topology == "integrated":
            beginning.update(data_volume=volume, database=digest(address))
        resumed = self.journal.get("phase") == "installing" and all(self.journal.get(name) == value for name, value in beginning.items())
        self.check_unrecorded(config, resumed)
        updater = self.updater()
        if topology == "named-only":
            self.record("installing", **beginning)
            self.bring_up(base, fresh=True)
            self.apply({"base": base, "state": self.new_state(topology, base, overrides, updater), "settings": {}})
            self.record("resumed")
            return
        self.check_writable(self.env_file)
        dispatch = only(config, lambda name: name == "dispatch")
        environment = environment_of(dispatch["services"]["dispatch"])
        check_database(environment["DATABASE_URL"], True)
        if environment["DATABASE_URL"] != address:
            raise Refusal(f"an override gives Dispatch another DATABASE_URL than {self.env_file}; set it there alone")
        check_ingress(environment)
        self.check_updater(updater, self.env_file)
        image = dispatch["services"]["dispatch"]["image"]
        image_selector(selector_of(image))
        self.have_image(image)
        if not resumed:
            if not execute(["docker", "volume", "inspect", volume]).returncode:
                raise Refusal(f"the volume {volume} exists, and a new installation makes its own; a Dispatch that this machine already runs is adopted")
            probe = copy.deepcopy(dispatch)
            probe["services"]["dispatch"].pop("volumes")
            self.in_dispatch(only(probe, lambda name: True), self.project, "empty-database")
            self.record("installing", **beginning)
        run("making Dispatch's data volume", ["docker", "volume", "create", volume])
        self.in_dispatch(dispatch, self.project, "new-identity")
        self.bring_up(base, fresh=True)
        self.check_dispatch(dispatch, volume)
        guard = self.measure(dispatch, self.project, False, empty_database=True)
        write_json(self.guard_file, guard, 0o640)
        try:
            self.start_dispatch(dispatch, self.project)
            self.check_running(dispatch)
        except BaseException:
            self.stop_dispatch(dispatch, self.project)
            raise
        guard["allow_empty_database"] = False
        state = self.new_state(topology, base, overrides, updater)
        state.update(self.dispatch_state(
            dispatch, dispatch_pin=self.settings.get("ENVOY_DISPATCH_IMAGE_TAG", ""), dispatch_schema=self.schema(dispatch),
            dispatch_project=self.project, dispatch_env_file=str(self.env_file), dispatch_files=[], data_volume=volume))
        following = {
            "base": self.base_file(state, base, dispatch), "dispatch": dispatch, "guard": guard, "state": state,
            "settings": {str(self.env_file): {"ENVOY_INSTALLATION_STATE": str(self.state_file)}},
        }
        if state["dispatch_pin"]:
            following["settings"][str(self.env_file)]["ENVOY_DISPATCH_IMAGE_SCHEMA"] = f"{state['dispatch_pin']}:{state['dispatch_schema']}"
        self.record("committed", next=following, env_file=str(self.env_file), project=self.project, intended_updater={**updater, "active": False})
        self.commit()

    def running_original(self, files, env_file, project):
        original = only(resolve(files, project, env_file, {"ENVOY_INSTALLATION_STATE": ""}), lambda name: name == "dispatch")
        service = original["services"].get("dispatch")
        container = self.container(project)
        if not service or not container:
            raise Refusal(f"the project {project} runs no Dispatch of the files given; adoption keeps a Dispatch that serves")
        inspected = json.loads(run("reading Dispatch's container", ["docker", "inspect", container]))[0]
        selector_of(inspected["Config"]["Image"])
        if service.get("network_mode") != "host" or inspected["HostConfig"]["NetworkMode"] != "host":
            raise Refusal("adoption keeps a Dispatch on the host's network, and this one is on another")
        image = json.loads(run("reading Dispatch's image", ["docker", "image", "inspect", inspected["Image"]]))[0]
        inherited = dict(pair.split("=", 1) for pair in image["Config"].get("Env") or [])
        actual = dict(pair.split("=", 1) for pair in inspected["Config"].get("Env") or [])
        wanted = {**inherited, **environment_of(service)}
        for name in sorted(set(actual) | set(wanted)):
            if actual.get(name, "") != wanted.get(name, ""):
                raise Refusal(f"the running Dispatch has another {name} than the files given, so they do not describe it")
        named = original.get("volumes") or {}
        described = {mount["target"]: named.get(mount.get("source"), {}).get("name") if mount["type"] == "volume" else mount.get("source") for mount in service.get("volumes") or []}
        mounted = {mount["Destination"]: mount["Name"] if mount["Type"] == "volume" else mount["Source"] for mount in inspected["Mounts"]}
        for target in sorted(set(described) | set(mounted)):
            if described.get(target) != mounted.get(target):
                raise Refusal(f"the running Dispatch has another mount at {target} than the files given, so they do not describe it")
        data = next((mount for mount in inspected["Mounts"] if mount["Destination"] == DATA_DIRECTORY and mount["Type"] == "volume"), None)
        if not data:
            raise Refusal(f"the running Dispatch keeps no Docker volume at {DATA_DIRECTORY}, so its signing identity has no volume to keep")
        return original, container, data["Name"]

    def adopt(self):
        given = self.arguments
        if not (given.dispatch_project and given.dispatch_env_file and given.dispatch_file):
            raise Refusal("adopt needs --dispatch-project, --dispatch-env-file and each --dispatch-file that the running Dispatch was started with")
        if self.mode() != "public":
            raise Refusal("adoption gives the setup a project authority; set ENVOY_PROJECT_ACCESS_MODE=public, or remove it, first")
        if self.state and self.state["topology"] != "named-only":
            raise Refusal(f"this installation has its Dispatch already ({self.state['topology']})")
        selector = image_selector(given.image_tag or self.settings.get("ENVOY_IMAGE_TAG", ""))
        env_file = protected(given.dispatch_env_file, self.trusted)
        files = [protected(path, self.trusted) for path in given.dispatch_file]
        project = given.dispatch_project
        original, container, volume = self.running_original(files, env_file, project)
        environment = environment_of(original["services"]["dispatch"])
        self.check_approval(project, environment, selector)
        host, port = check_ingress(environment)
        print(f"single-node: the approved browser address {host}:{port} keeps the risk it has today: a local user can take a port at or above {port_floor()} while Dispatch is down", file=sys.stderr)
        check_database(environment.get("DATABASE_URL", ""), False)
        hub = f"nats://127.0.0.1:{self.settings.get('NATS_PORT') or 422}"
        listener = f"http://127.0.0.1:{self.settings.get('ENVOY_LISTENER_PORT') or 920}"
        if environment.get("DISPATCH_NATS_DISABLED") or environment.get("NATS_URLS") != hub or environment.get("ENVOY_URL") != listener:
            raise Refusal(f"Dispatch must already use this setup's hub ({hub}) and listener ({listener}); adoption does not move it to them")
        overrides = self.overrides()
        base = only(self.setup_config("host", overrides), lambda name: True)
        if not self.state:
            self.check_unrecorded(base, self.journal.get("base_begun") == self.setup_identity(base))
        config = self.host_dispatch_config(files, env_file, project, selector, volume)
        pins = ("ENVOY_DISPATCH_IMAGE_TAG", "ENVOY_DISPATCH_IMAGE_SCHEMA", "ENVOY_INSTALLATION_STATE")
        held = read_settings(env_file, pins)
        fallback = {
            "base": read_json(self.state["base_config"]) if self.state else None, "state": self.state,
            "settings": {str(env_file): {name: held.get(name) for name in pins}},
        }
        self.begin("adopt", env_file, project, fallback)
        try:
            original, container, volume = self.running_original(files, env_file, project)
            self.have_image(f"{REPOSITORY}:{selector}")
            self.check_running(original)
            previous = self.previous(container, original)
            guard = self.measure(config, project, True)
            self.note(base_started=True, base_begun=self.setup_identity(base))
            self.bring_up(base)
            state = self.new_state("host", base, overrides, self.journal["intended_updater"])
            state.update(self.dispatch_state(
                config, dispatch_pin=selector, dispatch_schema=previous["schema"], dispatch_project=project,
                dispatch_env_file=str(env_file), dispatch_files=[str(path) for path in files], data_volume=volume))
            following = {
                "base": base, "dispatch": config, "guard": guard, "state": state,
                "settings": {str(env_file): {"ENVOY_DISPATCH_IMAGE_TAG": selector, "ENVOY_DISPATCH_IMAGE_SCHEMA": None, "ENVOY_INSTALLATION_STATE": str(self.state_file)}},
            }
            self.record("prepared", previous=previous, next=following)
        except BaseException:
            self.abandon()
            raise
        self.replace()

    def start(self):
        state = self.installed()
        if self.mode() != state["mode"]:
            raise Refusal(f"ENVOY_PROJECT_ACCESS_MODE selects {self.mode()}, and the installation is {state['mode']}")
        overrides = self.overrides()
        base, dispatch = self.selected(state, overrides)
        if state["topology"] == "host":
            dispatch = self.selected_host_dispatch(state, state["dispatch_image"])
        if overrides != state["overrides"]:
            raise Refusal("the --override-file list is not the installation's; change it with upgrade")
        if self.settings.get("ENVOY_IMAGE_TAG") != state["release"]:
            raise Refusal(f"ENVOY_IMAGE_TAG is {self.settings.get('ENVOY_IMAGE_TAG')}, and the installation runs {state['release']}; use upgrade")
        changed = [name for name, value in self.inputs().items() if state["inputs"].get(name) != value]
        if changed:
            raise Refusal(f"{self.env_file} has another {', '.join(changed)} than the installation; use upgrade for the setup's settings, and update for Dispatch's")
        recorded = only(read_json(state["base_config"]), lambda name: name != "dispatch")
        moved = difference(recorded, base)
        if moved:
            raise Refusal(f"{moved} is not the installation's; use upgrade")
        if dispatch:
            pin = read_settings(state["dispatch_env_file"], ("ENVOY_DISPATCH_IMAGE_TAG",)).get("ENVOY_DISPATCH_IMAGE_TAG", "")
            if pin != state["dispatch_pin"]:
                raise Refusal(f"{state['dispatch_env_file']} pins Dispatch's image at {pin or 'nothing'}, and the installation at {state['dispatch_pin'] or 'nothing'}; use update --image-tag")
            installed = read_json(state["dispatch_config"])
            moved = difference(installed, dispatch)
            if moved:
                raise Refusal(f"{moved} is not the installation's; use update")
            self.in_dispatch(installed, state["dispatch_project"], "check")
        self.bring_up(recorded)
        if dispatch:
            self.start_dispatch(installed, state["dispatch_project"])
            self.check_running(installed)

    def stop(self):
        state = self.installed()
        if state["mode"] == "public":
            self.stop_dispatch(read_json(state["dispatch_config"]), state["dispatch_project"])
        run("stopping the setup", compose([self.file("base.start.json", only(read_json(state["base_config"]), lambda name: name != "dispatch"))], self.project) + ["stop"], capture=False)

    def check_kept(self, state, installed, dispatch):
        old, new = environment_of(installed["services"]["dispatch"]), environment_of(dispatch["services"]["dispatch"])
        if browser_of(old) != browser_of(new) and state["topology"] == "host":
            raise Refusal("Dispatch's browser address or port changed, and the installation's approval names the old one")
        if database_name(old["DATABASE_URL"]) != database_name(new["DATABASE_URL"]):
            raise Refusal("DATABASE_URL names another database, and an installation's Dispatch keeps its own")
        check_ingress(new)

    def dispatch_change(self, state, base, dispatch, pin):
        installed = read_json(state["dispatch_config"])
        self.check_kept(state, installed, dispatch)
        container = self.container(state["dispatch_project"])
        if not container:
            raise Refusal("Dispatch does not run, so there is no serving Dispatch to go back to; run start first")
        self.have_image(dispatch["services"]["dispatch"]["image"])
        previous = self.previous(container, installed)
        guard = self.measure(dispatch, state["dispatch_project"], state["topology"] == "host")
        following = {**state, "updater": self.journal["intended_updater"], **self.dispatch_state(dispatch, dispatch_pin=pin)}
        settings = {"ENVOY_DISPATCH_IMAGE_TAG": pin or None, "ENVOY_DISPATCH_IMAGE_SCHEMA": None}
        return previous, {
            "base": self.base_file(state, base, dispatch), "dispatch": dispatch, "guard": guard, "state": following,
            "settings": {state["dispatch_env_file"]: settings},
        }

    def installed_outcome(self, state):
        pins = read_settings(state["dispatch_env_file"], PIN_SETTINGS)
        return {
            "base": read_json(state["base_config"]), "dispatch": read_json(state["dispatch_config"]), "guard": read_json(self.guard_file), "state": state,
            "settings": {state["dispatch_env_file"]: {name: pins.get(name) for name in ("ENVOY_DISPATCH_IMAGE_TAG", "ENVOY_DISPATCH_IMAGE_SCHEMA")}},
        }

    def update(self):
        state = self.installed()
        if state["mode"] != "public":
            raise Refusal("this installation runs no Dispatch; use upgrade")
        selector = image_selector(self.arguments.image_tag or state["dispatch_image"])
        pin = selector if self.arguments.image_tag else state["dispatch_pin"]
        base, dispatch = self.selected(state, state["overrides"], state["release"], selector)
        if state["topology"] == "host":
            dispatch = self.selected_host_dispatch(state, selector)
        recorded = only(read_json(state["base_config"]), lambda name: name != "dispatch")
        moved = difference(recorded, base)
        if moved:
            raise Refusal(f"{moved} is not the installation's; apply the setup's settings with upgrade first")
        if not difference(read_json(state["dispatch_config"]), dispatch):
            pins = {"ENVOY_DISPATCH_IMAGE_TAG": pin or None, "ENVOY_DISPATCH_IMAGE_SCHEMA": f"{pin}:{state['dispatch_schema']}" if pin else None}
            self.apply({"state": {**state, "dispatch_pin": pin, "inputs": self.inputs()}, "settings": {state["dispatch_env_file"]: pins}})
            print("single-node: Dispatch has this image and these settings already")
            return
        self.begin("update", state["dispatch_env_file"], state["dispatch_project"], self.installed_outcome(state))
        try:
            previous, following = self.dispatch_change({**state, "inputs": self.inputs()}, recorded, dispatch, pin)
            self.record("prepared", previous=previous, next=following)
        except BaseException:
            self.abandon()
            raise
        self.replace()

    def upgrade(self):
        state = self.installed()
        if self.mode() != state["mode"]:
            raise Refusal(f"an upgrade keeps the installation's mode, {state['mode']}; adopt gives a named-only installation its Dispatch")
        release = image_selector(self.arguments.image_tag or self.settings.get("ENVOY_IMAGE_TAG", ""))
        overrides = self.overrides()
        follows = state["topology"] == "integrated" and not state["dispatch_pin"]
        selector = release if follows else state.get("dispatch_image")
        base, dispatch = self.selected(state, overrides, release, selector)
        env_file = str(self.env_file)
        after = {**state, "release": release, "release_dir": str(HERE), "overrides": overrides, "inputs": self.inputs()}
        if release != self.settings.get("ENVOY_IMAGE_TAG"):
            self.check_writable(self.env_file)
        if state["topology"] != "integrated" or not difference(read_json(state["dispatch_config"]), dispatch):
            updater = self.unfinished_updater()
            self.journal = {"intended_updater": updater} if updater else {}
            self.record("upgrading", action="upgrade", release=release)
            self.bring_up(base)
            self.apply({"base": self.base_file(state, base, dispatch), "state": after, "settings": {env_file: {"ENVOY_IMAGE_TAG": release}}})
            if updater:
                self.set_updater(updater, "start")
            self.record("resumed")
            return
        fallback = self.installed_outcome(state)
        self.begin("upgrade", state["dispatch_env_file"], state["dispatch_project"], fallback)
        try:
            previous, following = self.dispatch_change(after, base, dispatch, state["dispatch_pin"])
            following["settings"][env_file]["ENVOY_IMAGE_TAG"] = release
            self.record("upgrading", release=release)
            self.bring_up(base)
        except BaseException:
            if self.journal["phase"] == "upgrading":
                self.set_updater(self.journal["intended_updater"], "start")
            else:
                self.abandon()
            raise
        kept = state["dispatch_image"]
        fallback.update(
            base=self.base_file(state, base, fallback["dispatch"]), state={**after, "dispatch_pin": kept},
            settings={env_file: {"ENVOY_IMAGE_TAG": release, "ENVOY_DISPATCH_IMAGE_TAG": kept, "ENVOY_DISPATCH_IMAGE_SCHEMA": f"{kept}:{previous['schema']}"}})
        self.record("prepared", previous=previous, next=following, fallback=fallback)
        self.replace()


ACTIONS = ("install", "start", "stop", "upgrade", "update", "adopt", "recover")
DESCRIPTION = """Starts, stops and changes the one-machine setup from a protected copy of a release's deploy/
directory, as the user who starts Dispatch. Every start checks the settings, the directories, the ports,
Dispatch's credentials and its database's migrations first, and refuses before it stops anything.

  install   the first start: the setup alone (ENVOY_PROJECT_ACCESS_MODE=named-only), or with a new
            Dispatch on its network (public, the default), whose database must be empty
  start     starts the committed installation, and refuses a setting that changed since
  stop      stops every service; volumes, credentials and Dispatch's database stay
  upgrade   moves the setup to a release (--image-tag, or ENVOY_IMAGE_TAG) and applies changed settings;
            a Dispatch that install made moves with it until update pins it, an adopted one never
  update    moves Dispatch alone to an image (--image-tag), or applies its changed settings
  adopt     gives the setup the Dispatch that this machine already runs on the host's network, in place;
            --approval-file, which only root can write, names what a person approved:
            {"installation": <--dispatch-project>, "browser_host": ..., "browser_port": ..., "image": ...}
  recover   ends an interrupted or failed change: back to the previous Dispatch while its database's
            migrations are unchanged, or forward to --image-tag

Where a release gives the running hub another configuration, start, upgrade and adopt restart the hub once
their checks have passed and before they provision, so every client connects again.
A replaced Dispatch is down between its stop and its first healthy answer; nobody has measured that time.
A successful command says nothing about whether a message to a public project arrives: send one.
"""


def main():
    parser = argparse.ArgumentParser(prog="single-node.sh", formatter_class=argparse.RawDescriptionHelpFormatter, description=DESCRIPTION)
    parser.add_argument("action", choices=ACTIONS)
    parser.add_argument("--env-file", default=str(HERE / ".env"), help="the setup's env file, by its absolute path")
    parser.add_argument("--project", default="envoy-single-node", help="the setup's Compose project")
    parser.add_argument("--override-file", action="append", default=[], help="another Compose file for the setup, recorded with it; repeatable")
    parser.add_argument("--retained-generation", type=int, help="the highest role generation that any retained destination recorded; needed when the setup's volumes are gone")
    parser.add_argument("--image-tag", help="a release version or full commit, with or without @sha256:<digest>")
    parser.add_argument("--updater-unit", default="", help="the systemd unit that runs autodeploy.sh for this Dispatch")
    parser.add_argument("--dispatch-project", help="adopt: the running Dispatch's Compose project")
    parser.add_argument("--dispatch-env-file", help="adopt: its env file")
    parser.add_argument("--dispatch-file", action="append", default=[], help="adopt: each of its Compose files, in order")
    parser.add_argument("--approval-file", help="adopt: the approval of its browser address and image")
    parser.add_argument("--state-file", help="an installation's state.json, in place of --env-file and --project")
    parser.add_argument("--from-updater", action="store_true", help=argparse.SUPPRESS)
    arguments = parser.parse_args()
    if arguments.retained_generation is not None and arguments.retained_generation < 0:
        parser.error("--retained-generation is 0 or more")
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    try:
        installation = Installation(arguments)
        if arguments.action not in ("recover", "stop"):
            installation.settle(arguments.action)
        getattr(installation, arguments.action)()
    except (Refusal, OSError, ValueError) as error:
        print(f"single-node: refused: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
