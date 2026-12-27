import argparse
import ast
import json
import os
import posixpath
import re
import subprocess
import sys


DOCKERFILE = "packages/daemon/docker/worker.Dockerfile"
IGNORE_FILES = (f"{DOCKERFILE}.dockerignore", ".dockerignore")
RELEASE_TARGETS = ".github/go-release-targets.json"
OTHER_INPUTS = {
    ".bazelversion",
    ".github/actions/worker-notice-sources/",
    "packages/pi-envoy/.changes/unreleased/",
    "packages/pi-envoy/.changie.yaml",
    "packages/pi-legion/.changes/unreleased/",
    "packages/pi-legion/.changie.yaml",
    "bazel/bun/repositories.bzl",
    "bazel/images/worker_notice_sources.bzl",
    "scripts/daemon-contract-order.sh",
}
WORKER_WORKFLOW_SECTIONS = {
    ".github/workflows/release.yaml": {
        "jobs": ("release",),
    },
    ".github/workflows/release-ordered.yaml": {
        "jobs": ("plan_legion", "worker_image"),
        "env": ("LEGION_VERSION_ARGS", "PI_ENVOY_VERSION_ARGS", "PI_LEGION_VERSION_ARGS"),
    },
}
NOTICE_RULES = {
    "MODULE.bazel": "codegraph_cli_deps",
    "bazel/images/BUILD.bazel": "worker_notice_sources",
    "bazel/images/images.MODULE.bazel": "worker_notice_sources",
}
NON_CONTEXT_INSTRUCTIONS = {
    "ARG", "CMD", "ENTRYPOINT", "ENV", "EXPOSE", "HEALTHCHECK", "LABEL",
    "MAINTAINER", "SHELL", "STOPSIGNAL", "USER", "VOLUME", "WORKDIR",
}
PATH = re.compile(r"[\w./*-]+", re.ASCII)
HEREDOC = re.compile(r"[^<]*[ \t]<<(?P<quote>['\"]?)(?P<end>[a-zA-Z_][a-zA-Z0-9_]*)(?P=quote)")


def git(*args, lazy_fetch=False):
    result = subprocess.run(
        ["git", "--no-replace-objects", *args],
        env={**os.environ, "GIT_NO_LAZY_FETCH": "0" if lazy_fetch else "1"},
        capture_output=True,
    )
    if result.returncode:
        detail = result.stderr.decode(errors="replace").strip()
        raise ValueError(f"git {args[0]} failed: {detail or args[-1]}")
    return result.stdout


def tree(ref):
    commit = git("rev-parse", "--verify", "--end-of-options", f"{ref}^{{commit}}").decode().strip()
    entries = {}
    for entry in git("ls-tree", "-rz", "--full-tree", commit).split(b"\0"):
        if entry:
            metadata, path = entry.split(b"\t", 1)
            mode, _, oid = metadata.decode().split()
            entries[os.fsdecode(path)] = (mode, oid)
    return entries


def read_blob(entries, path):
    mode, oid = entries[path]
    if mode not in {"100644", "100755"}:
        raise ValueError(f"{path} is not a regular file")
    return git("cat-file", "blob", oid, lazy_fetch=True).decode("utf-8-sig")


def instructions(text):
    lines = iter(enumerate(text.split("\n"), 1))
    pending = ""
    for number, raw in lines:
        line = raw.rstrip(" \t\r")
        if not line or line.lstrip().startswith("#"):
            if re.match(r"\s*#\s*(?:syntax|escape)\s*=", line, re.IGNORECASE):
                raise ValueError(f"line {number}: unsupported Dockerfile parser directive")
            continue
        if line.endswith("\\") and not line.endswith("\\\\"):
            pending += line[:-1]
            continue
        parts = (pending + line).split(maxsplit=1)
        pending = ""
        if len(parts) != 2:
            raise ValueError(f"line {number}: incomplete Dockerfile instruction")
        instruction, argument = parts[0].upper(), parts[1]
        if instruction in {"RUN", "COPY", "ADD"} and "<<" in argument:
            heredoc = HEREDOC.fullmatch(argument) if instruction == "RUN" else None
            if heredoc is None:
                raise ValueError(f"line {number}: unsupported Dockerfile heredoc")
            for _, raw in lines:
                if raw.rstrip("\r") == heredoc["end"]:
                    break
            else:
                raise ValueError(f"line {number}: unterminated Dockerfile heredoc")
        yield number, instruction, argument
    if pending:
        raise ValueError("unterminated Dockerfile continuation")


def options(argument):
    flags = []
    while argument.startswith("--"):
        parts = argument.split(maxsplit=1)
        token = parts[0]
        if len(parts) != 2 or not re.fullmatch(r"--[a-z]+(?:=[\w./,:=+-]+)?", token, re.ASCII):
            raise ValueError(f"unsupported Dockerfile option {token!r}")
        key, _, value = token[2:].partition("=")
        flags.append((key, value))
        argument = parts[1]
    return flags, argument


def source_path(value, wildcard=False):
    allowed = PATH.fullmatch(value) and ".." not in value.split("/")
    if not allowed or "**" in value or ("*" in value and not wildcard):
        raise ValueError(f"unsupported context source {value!r}")
    return posixpath.normpath(value.strip("/") or ".")


def copy_sources(instruction, argument, contexts):
    options_found, paths = options(argument)
    flags = dict(options_found)
    if len(flags) != len(options_found):
        raise ValueError(f"duplicate {instruction} option in {argument!r}")
    context = flags.pop("from", None)
    if context is not None and (instruction != "COPY" or context not in contexts):
        raise ValueError(f"unsupported {instruction} context {context!r}")
    if flags.keys() - {"chmod", "chown", "link"} or any(
        flag in flags and not flags[flag] for flag in ("chmod", "chown")
    ):
        raise ValueError(f"unsupported {instruction} option in {argument!r}")
    words = json.loads(paths) if paths.startswith("[") else paths.split()
    if not isinstance(words, list) or len(words) < 2 or not all(isinstance(word, str) for word in words):
        raise ValueError(f"invalid {instruction} sources in {argument!r}")
    if not context:
        yield from (source_path(path, wildcard=True) for path in words[:-1])


def run_sources(argument, contexts):
    aliases = {"src": "source", "dst": "target", "destination": "target", "readonly": "ro", "readwrite": "rw"}
    flags, _ = options(argument)
    for option, value in flags:
        if option == "network" and value in {"default", "none", "host"}:
            continue
        if option != "mount":
            raise ValueError(f"unsupported RUN option --{option}")
        mount = {}
        for field in value.split(","):
            key, _, setting = field.partition("=")
            key = aliases.get(key, key)
            if key in mount:
                raise ValueError(f"duplicate RUN mount key {key!r}")
            mount[key] = setting
        kind = mount.pop("type", "bind")
        if kind == "tmpfs" and not mount.keys() - {"target", "size"}:
            continue
        if kind != "bind" or mount.keys() - {"from", "source", "target", "ro", "rw"}:
            raise ValueError(f"unsupported RUN mount {value!r}")
        if not mount.get("target"):
            raise ValueError(f"missing RUN mount target in {value!r}")
        context = mount.get("from", "")
        if context and context not in contexts:
            raise ValueError(f"unknown RUN mount context {context!r}")
        if not context:
            yield source_path(mount.get("source", "") or ".")


def context_sources(text):
    contexts = {"worker-notice-sources"}
    sources = set()
    for line, instruction, argument in instructions(text):
        try:
            if instruction == "FROM":
                stage = re.fullmatch(r"[\w./:@-]+(?:[ \t]+AS[ \t]+([\w.-]+))?", argument, re.ASCII | re.IGNORECASE)
                if stage is None:
                    raise ValueError(f"unsupported FROM {argument!r}")
                if stage[1]:
                    contexts.add(stage[1].lower())
            elif instruction in {"COPY", "ADD"}:
                sources.update(copy_sources(instruction, argument, contexts))
            elif instruction == "RUN":
                sources.update(run_sources(argument, contexts))
            elif instruction not in NON_CONTEXT_INSTRUCTIONS:
                raise ValueError(f"unsupported Dockerfile instruction {instruction}")
        except ValueError as exc:
            raise ValueError(f"{DOCKERFILE}:{line}: {exc}") from exc
    if not sources:
        raise ValueError(f"no repository sources found in {DOCKERFILE}")
    return sources


def ignore_rules(text):
    for raw in text.split("\n"):
        if raw.startswith("#") or not raw.strip():
            continue
        pattern = raw.strip()
        include = pattern.startswith("!")
        if include:
            pattern = pattern[1:].strip()
        if not PATH.fullmatch(pattern) or ".." in pattern.split("/"):
            raise ValueError(f"unsupported Docker ignore rule {raw!r}")
        pattern = posixpath.normpath(pattern.strip("/") or ".")
        if pattern == ".":
            continue
        if any("**" in part and part != "**" for part in pattern.split("/")):
            raise ValueError(f"unsupported Docker ignore wildcard {raw!r}")
        regex = re.escape(pattern).replace(r"\*\*/", "(?:.*/)?").replace(r"\*\*", ".*").replace(r"\*", "[^/]*")
        yield include, re.compile(regex)


def path_prefixes(path):
    while path:
        yield path
        path = path.rpartition("/")[0]


def included(path, rules):
    prefixes = tuple(path_prefixes(path))
    result = True
    for include, pattern in rules:
        if any(pattern.fullmatch(prefix) for prefix in prefixes):
            result = include
    return result


def path_matcher(patterns):
    return re.compile("|".join(re.escape(path).replace(r"\*", "[^/]*") for path in sorted(patterns)))


def external_input(path):
    return (
        path.endswith("/.gitattributes")
        or path == ".gitattributes"
        or path in OTHER_INPUTS
        or any(f"{prefix}/" in OTHER_INPUTS for prefix in path_prefixes(path))
    )

def sections(text, indent):
    pattern = rf"^{' ' * indent}([A-Za-z0-9_-]+):(?=\s|$)"
    matches = list(re.finditer(pattern, text, re.MULTILINE))
    blocks = {}
    for index, match in enumerate(matches):
        end = matches[index + 1].start() if index + 1 < len(matches) else len(text)
        name = match[1]
        if name in blocks:
            raise ValueError(f"duplicate workflow key {name!r}")
        blocks[name] = text[match.start():end].rstrip()
    return blocks


def workflow_inputs(text, groups):
    root = sections(text, 0)
    blocks = []
    for group, keys in groups.items():
        if root[group].splitlines()[0] != f"{group}:":
            raise ValueError(f"unsupported workflow block {group!r}")
        children = sections(root[group], 2)
        blocks.extend(children[key] for key in keys)
    body = "\n".join(blocks)
    anchors = set(re.findall(r"(?m)(?::|^ +-) +&([A-Za-z0-9_-]+)\b", body))
    aliases = set(re.findall(r"(?m)(?::|^ +-) +\*([A-Za-z0-9_-]+)\b", body))
    if aliases - anchors:
        raise ValueError("worker recipe refers to an anchor outside its build blocks")
    return body


def notice_inputs(text, name):
    matches = []
    for statement in ast.parse(text).body:
        if isinstance(statement, ast.Assign) and any(
            isinstance(target, ast.Name) and target.id == name for target in statement.targets
        ):
            matches.append(statement)
        elif isinstance(statement, ast.Expr) and isinstance(statement.value, ast.Call) and any(
            keyword.arg == "name" and isinstance(keyword.value, ast.Constant) and keyword.value.value == name
            for keyword in statement.value.keywords
        ):
            matches.append(statement)
    if not matches:
        raise ValueError(f"could not find notice declaration {name!r}")
    return [ast.dump(statement) for statement in matches]


def configuration_changed(path, base, head):
    if path not in base or path not in head:
        return True
    before = read_blob(base, path)
    after = read_blob(head, path)
    if path == RELEASE_TARGETS:
        previous, current = json.loads(before), json.loads(after)
        if not all(isinstance(value, dict) and isinstance(value.get("legion"), list)
                   for value in (previous, current)):
            raise ValueError(f"{path} must list the Legion archive platforms")
        return previous["legion"] != current["legion"]
    if path in WORKER_WORKFLOW_SECTIONS:
        groups = WORKER_WORKFLOW_SECTIONS[path]
        current = workflow_inputs(after, groups)
        try:
            return workflow_inputs(before, groups) != current
        except KeyError:
            return True
    name = NOTICE_RULES[path]
    return notice_inputs(before, name) != notice_inputs(after, name)


def changed(base_ref, head_ref, release_paths=()):
    base, head = tree(base_ref), tree(head_ref)
    sources = context_sources(read_blob(head, DOCKERFILE))
    ignore = next((path for path in IGNORE_FILES if path in head), None)
    rules = tuple(ignore_rules(read_blob(head, ignore))) if ignore else ()
    paths = path_matcher(sources)
    source_prefixes = path_matcher({prefix for source in sources for prefix in path_prefixes(source)})

    def from_context(path):
        return "." in sources or any(paths.fullmatch(prefix) for prefix in path_prefixes(path))

    for path in head.keys() | base.keys():
        if head.get(path) == base.get(path):
            continue
        if any(path == source or (source.endswith("/") and path.startswith(source)) for source in release_paths):
            return True
        if path == DOCKERFILE or path in IGNORE_FILES or external_input(path):
            return True
        if path == RELEASE_TARGETS or path in WORKER_WORKFLOW_SECTIONS or path in NOTICE_RULES:
            if configuration_changed(path, base, head):
                return True
            continue
        if (from_context(path) or source_prefixes.fullmatch(path)) and included(path, rules):
            return True

    for path, (mode, _) in head.items():
        if mode == "120000" and (
            external_input(path) or (source_prefixes.fullmatch(path) and included(path, rules))
        ):
            raise ValueError(f"cannot resolve a symbolic link at build source {path!r}")
    return False


def source_key(ref):
    commit = git("rev-parse", "--verify", "--end-of-options", f"{ref}^{{commit}}").decode().strip()
    workflow = git("show", f"{commit}:.github/workflows/release-ordered.yaml", lazy_fetch=True).decode()
    env = sections(sections(workflow, 0)["env"], 2)
    paths = ["packages/daemon/.changes/unreleased/"]
    for name in ("PI_LEGION_VERSION_ARGS", "PI_ENVOY_VERSION_ARGS", "CLAUDE_ENVOY_VERSION_ARGS"):
        args = env[name].split()
        inputs = args[args.index("--") + 1:]
        if not inputs or not all(re.fullmatch(r"[\w./-]+", path) for path in inputs):
            raise ValueError(f"unsupported package paths in {name}")
        paths.extend(inputs)
    while True:
        parents = git("rev-list", "--parents", "-1", commit).decode().split()
        if len(parents) == 1 or changed(parents[1], commit, paths):
            return commit
        commit = parents[1]


def main():
    parser = argparse.ArgumentParser(description="Compare worker build inputs in two Git commits.")
    parser.add_argument("--source", action="store_true", help="Find the last first-parent worker or package input change.")
    parser.add_argument("base")
    parser.add_argument("head", nargs="?")
    args = parser.parse_args()
    if args.source == bool(args.head):
        parser.error("use --source REF or BASE HEAD")
    try:
        if args.source:
            print(source_key(args.base))
            return 0
        result = changed(args.base, args.head)
    except KeyError as exc:
        print(f"worker-inputs: missing build input {exc}", file=sys.stderr)
        return 1
    except (ValueError, OSError, SyntaxError) as exc:
        print(f"worker-inputs: {exc}", file=sys.stderr)
        return 1
    print(f"changed={'true' if result else 'false'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
