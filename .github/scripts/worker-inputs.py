import argparse
import json
import os
import posixpath
import re
import subprocess
import sys


DOCKERFILE = "packages/daemon/docker/worker.Dockerfile"
IGNORE_FILES = (f"{DOCKERFILE}.dockerignore", ".dockerignore")
OTHER_INPUTS = {
    ".bazelrc",
    ".bazelversion",
    ".github/actions/setup-bazel/",
    ".github/actions/worker-notice-sources/",
    ".github/ci-tools.yaml",
    ".github/scripts/ci-tools.sh",
    ".github/workflows/release.yaml",
    ".github/workflows/release-ordered.yaml",
    "packages/pi-envoy/.changes/unreleased/",
    "packages/pi-envoy/.changie.yaml",
    "packages/pi-legion/.changes/unreleased/",
    "packages/pi-legion/.changie.yaml",
    "MODULE.bazel",
    "MODULE.bazel.lock",
    "bazel/bun/repositories.bzl",
    "bazel/images/BUILD.bazel",
    "bazel/images/images.MODULE.bazel",
    "bazel/images/worker_notice_sources.bzl",
    "scripts/daemon-contract-order.sh",
}
NON_CONTEXT_INSTRUCTIONS = {
    "ARG", "CMD", "ENTRYPOINT", "ENV", "EXPOSE", "HEALTHCHECK", "LABEL",
    "MAINTAINER", "SHELL", "STOPSIGNAL", "USER", "VOLUME", "WORKDIR",
}
PATH = re.compile(r"[\w./*-]+", re.ASCII)
HEREDOC = re.compile(r"[^<]*[ \t]<<(?P<quote>['\"]?)(?P<end>[a-zA-Z_][a-zA-Z0-9_]*)(?P=quote)")


def git(*args):
    result = subprocess.run(
        ["git", "--no-replace-objects", *args],
        env={**os.environ, "GIT_NO_LAZY_FETCH": "1"},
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
    return git("cat-file", "blob", oid).decode("utf-8-sig")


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


def changed(base_ref, head_ref):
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
        if path == DOCKERFILE or path in IGNORE_FILES or external_input(path):
            return True
        if (from_context(path) or source_prefixes.fullmatch(path)) and included(path, rules):
            return True

    for path, (mode, _) in head.items():
        if mode == "120000" and (
            external_input(path) or (source_prefixes.fullmatch(path) and included(path, rules))
        ):
            raise ValueError(f"cannot resolve a symbolic link at build source {path!r}")
    return False


def main():
    parser = argparse.ArgumentParser(description="Compare worker build inputs in two Git commits.")
    parser.add_argument("base")
    parser.add_argument("head")
    args = parser.parse_args()
    try:
        result = changed(args.base, args.head)
    except KeyError as exc:
        print(f"worker-inputs: missing build input {exc}", file=sys.stderr)
        return 1
    except (ValueError, OSError) as exc:
        print(f"worker-inputs: {exc}", file=sys.stderr)
        return 1
    print(f"changed={'true' if result else 'false'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
