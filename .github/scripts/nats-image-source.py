#!/usr/bin/env python3
"""Stage an isolated Go source candidate and inspect binaries from never-started images."""

import argparse
import base64
import difflib
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys
import zipfile

NATS = "github.com/nats-io/nats.go"
MODULES = ("packages/envoy", "packages/daemon", "packages/envoy/infra")
MANIFESTS = tuple(f"{module}/go.{extension}" for module in MODULES for extension in ("mod", "sum")) + (
    "go.work", "go.work.sum",
)


class Failure(Exception):
    def __init__(self, kind, detail, exit_code=1):
        super().__init__(detail)
        self.kind = kind
        self.exit_code = exit_code

    def record(self):
        return {"kind": self.kind, "detail": str(self)}


class Parser(argparse.ArgumentParser):
    def error(self, message):
        raise Failure("invalid-invocation", message, 64)


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def parsed_json(raw, description):
    try:
        return json.loads(raw)
    except (ValueError, UnicodeError) as error:
        raise Failure("parse-error", f"{description}: {error}") from error


def run(argv, evidence, cwd=None, env=None):
    evidence.parent.mkdir(parents=True, exist_ok=True)
    invocation = {"argv": [str(arg) for arg in argv], "cwd": str(cwd) if cwd else None}
    write_json(Path(f"{evidence}.command.json"), invocation)
    try:
        result = subprocess.run(invocation["argv"], cwd=cwd, env=env, capture_output=True)
    except OSError as error:
        invocation["error"] = str(error)
        write_json(Path(f"{evidence}.command.json"), invocation)
        raise Failure("command-error", f"cannot run {argv[0]}: {error}") from error
    Path(f"{evidence}.stdout").write_bytes(result.stdout)
    Path(f"{evidence}.stderr").write_bytes(result.stderr)
    invocation["returncode"] = result.returncode
    write_json(Path(f"{evidence}.command.json"), invocation)
    if result.returncode:
        raise Failure("command-error", f"{argv[0]} exited {result.returncode}; evidence: {evidence}")
    return result.stdout


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def candidate_from_json(raw):
    candidate = parsed_json(raw, "candidate JSON")
    fields = (
        "importpath", "required_version", "replacement_path", "replacement_version",
        "replacement_commit", "candidate_tree", "sum", "go_mod_sum",
    )
    if not isinstance(candidate, dict) or any(
        not isinstance(candidate.get(field), str) or not candidate[field] for field in fields
    ):
        raise Failure("invalid-invocation", "candidate must contain every source-proof string field", 64)
    if candidate["importpath"] != NATS or candidate["replacement_path"] == NATS:
        raise Failure("invalid-invocation", "candidate must replace the original NATS import path", 64)
    path = candidate["replacement_path"]
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._~/-]*", path) or any(
        part in ("", ".", "..") for part in path.split("/")
    ) or "." not in path.split("/")[0]:
        raise Failure("invalid-invocation", "replacement_path must be a versioned module path", 64)
    for field in ("required_version", "replacement_version"):
        if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?(?:\+[A-Za-z0-9.-]+)?", candidate[field]):
            raise Failure("invalid-invocation", f"{field} must be an exact Go module version", 64)
    for field in ("replacement_commit", "candidate_tree"):
        if not re.fullmatch(r"[0-9a-f]{40}", candidate[field]):
            raise Failure("invalid-invocation", f"{field} must be a full Git object ID", 64)
    suffix = re.search(r"[0-9]{14}-([0-9a-f]{12})$", candidate["replacement_version"])
    if suffix and not candidate["replacement_commit"].startswith(suffix[1]):
        raise Failure("invalid-invocation", "replacement version and commit disagree", 64)
    for field in ("sum", "go_mod_sum"):
        try:
            digest = base64.b64decode(candidate[field][3:], validate=True)
        except ValueError as error:
            raise Failure("invalid-invocation", f"{field} must be a Go h1 checksum", 64) from error
        if not candidate[field].startswith("h1:") or len(digest) != 32:
            raise Failure("invalid-invocation", f"{field} must be a Go h1 checksum", 64)
    return candidate


def module_zip_sum(path):
    digest = hashlib.sha256()
    with zipfile.ZipFile(path) as archive:
        names = archive.namelist()
        if len(names) != len(set(names)) or any("\n" in name for name in names):
            raise Failure("parse-error", "module zip has duplicate or newline-containing names")
        for name in sorted(names):
            with archive.open(name) as stream:
                content = hashlib.file_digest(stream, "sha256").hexdigest()
            digest.update(f"{content}  {name}\n".encode())
    return "h1:" + base64.b64encode(digest.digest()).decode()


def module_mod_sum(path):
    line = f"{sha256(path)}  go.mod\n".encode()
    return "h1:" + base64.b64encode(hashlib.sha256(line).digest()).decode()


def source_refusal(detail):
    raise Failure("source-selection-refusal", detail, 65)


def stage(args, candidate, out, report):
    source, dest = Path(args.source).resolve(), Path(args.dest).resolve()
    if not source.is_dir() or not (source / ".git").exists():
        raise Failure("invalid-invocation", "--source must be a Git checkout", 64)
    if dest == source or dest.is_relative_to(source) or source.is_relative_to(dest):
        raise Failure("invalid-invocation", "source and disposable context must not overlap", 64)
    if out == source or out.is_relative_to(source) or source.is_relative_to(out):
        raise Failure("invalid-invocation", "evidence and source must not overlap", 64)
    if dest == out or dest.is_relative_to(out) or out.is_relative_to(dest):
        raise Failure("invalid-invocation", "evidence and disposable context must not overlap", 64)
    if dest.exists():
        raise Failure("invalid-invocation", "--dest must not already exist", 64)
    report["context"] = str(dest)
    report["source"] = {
        "path": str(source),
        "commit": run(["git", "-C", str(source), "rev-parse", "HEAD"], out / "source-commit").decode().strip(),
        "tree": run(["git", "-C", str(source), "rev-parse", "HEAD^{tree}"], out / "source-tree").decode().strip(),
        "status": run(["git", "--no-optional-locks", "-C", str(source), "status", "--porcelain=v1", "--untracked-files=normal"], out / "source-status").decode(),
    }
    before = {name: (source / name).read_bytes() for name in MANIFESTS}
    for name, content in before.items():
        path = out / "manifests" / f"{name}.before"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content)

    def ignore(directory, names):
        excluded = {".git", ".jj", ".codegraph", ".cache", "__pycache__", "node_modules"}
        if Path(directory) == source:
            excluded.update(("bazel-bin", "bazel-out", "bazel-testlogs", f"bazel-{source.name}"))
        return [name for name in names if name in excluded]

    shutil.copytree(source, dest, symlinks=True, ignore=ignore)
    for name in MANIFESTS:
        if not (dest / name).resolve().is_relative_to(dest):
            raise Failure("invalid-invocation", f"staged manifest escapes disposable context: {name}", 64)
    env = dict(os.environ, GOWORK="off", GOFLAGS="", GOENV="off")
    report["downloads"] = []
    report["manifests"] = []
    try:
        for index, module in enumerate(MODULES):
            cwd, evidence = dest / module, out / "modules" / f"{index:03d}"
            manifest = parsed_json(run(["go", "mod", "edit", "-json"], evidence / "before", cwd, env), "go.mod")
            required = [entry for entry in (manifest.get("Require") or []) if entry.get("Path") == NATS]
            if len(required) != 1 or required[0].get("Version") != candidate["required_version"]:
                source_refusal(f"{module} does not require the declared original NATS version")
            for replacement in manifest.get("Replace") or []:
                old = replacement["Old"]
                if old["Path"] == NATS:
                    selector = NATS + ("@" + old["Version"] if old.get("Version") else "")
                    run(["go", "mod", "edit", f"-dropreplace={selector}"], evidence / "drop-replace", cwd, env)
            replacement = f"{NATS}@{candidate['required_version']}={candidate['replacement_path']}@{candidate['replacement_version']}"
            run(["go", "mod", "edit", f"-replace={replacement}"], evidence / "replace", cwd, env)
            metadata = parsed_json(run([
                "go", "mod", "download", "-json",
                f"{candidate['replacement_path']}@{candidate['replacement_version']}",
            ], evidence / "download", cwd, env), "go mod download")
            observed = {"module": module, "metadata": metadata}
            report["downloads"].append(observed)
            write_json(evidence / "download.json", metadata)
            if not isinstance(metadata, dict) or metadata.get("Error"):
                raise Failure("parse-error", "go mod download did not report successful module metadata")
            for key in ("Zip", "GoMod", "Sum", "GoModSum", "Path", "Version"):
                if not isinstance(metadata.get(key), str) or not metadata[key]:
                    raise Failure("parse-error", f"go mod download omitted {key}")
            observed["verified_zip_sum"] = module_zip_sum(Path(metadata["Zip"]))
            observed["verified_go_mod_sum"] = module_mod_sum(Path(metadata["GoMod"]))
            if (
                metadata["Path"] != candidate["replacement_path"]
                or metadata["Version"] != candidate["replacement_version"]
                or metadata["Sum"] != candidate["sum"]
                or metadata["GoModSum"] != candidate["go_mod_sum"]
                or observed["verified_zip_sum"] != candidate["sum"]
                or observed["verified_go_mod_sum"] != candidate["go_mod_sum"]
            ):
                source_refusal(f"{module}: downloaded module identity or checksums disagree with candidate")
            origin = metadata.get("Origin")
            if isinstance(origin, dict) and origin.get("Hash") and origin["Hash"] != candidate["replacement_commit"]:
                source_refusal(f"{module}: downloaded origin commit disagrees with candidate")
            sums_path = cwd / "go.sum"
            sums = sums_path.read_text().splitlines()
            for version, checksum in ((candidate["replacement_version"], metadata["Sum"]),
                                      (candidate["replacement_version"] + "/go.mod", metadata["GoModSum"])):
                prefix = f"{candidate['replacement_path']} {version} "
                if any(line.startswith(prefix) and line != prefix + checksum for line in sums):
                    source_refusal(f"{module}: existing checksum disagrees with downloaded module")
                if prefix + checksum not in sums:
                    sums.append(prefix + checksum)
            sums_path.write_text("\n".join(sorted(set(sums))) + "\n")
            staged = parsed_json(run(["go", "mod", "edit", "-json"], evidence / "after", cwd, env), "staged go.mod")
            actual = [entry for entry in (staged.get("Replace") or []) if entry["Old"]["Path"] == NATS]
            expected = {"Old": {"Path": NATS, "Version": candidate["required_version"]},
                        "New": {"Path": candidate["replacement_path"], "Version": candidate["replacement_version"]}}
            if actual != [expected]:
                source_refusal(f"{module}: staged replacement does not select the candidate")
    finally:
        for name, content in before.items():
            staged_content = (dest / name).read_bytes()
            path = out / "manifests" / name
            Path(f"{path}.after").write_bytes(staged_content)
            diff = "".join(difflib.unified_diff(
                content.decode().splitlines(keepends=True), staged_content.decode().splitlines(keepends=True),
                fromfile=f"source/{name}", tofile=f"context/{name}",
            ))
            Path(f"{path}.diff").write_text(diff)
            unchanged = (source / name).read_bytes() == content
            report["manifests"].append({
                "path": name, "before_sha256": hashlib.sha256(content).hexdigest(),
                "after_sha256": hashlib.sha256(staged_content).hexdigest(),
                "source_unchanged": unchanged, "diff": str(Path(f"{path}.diff").relative_to(out)),
            })
            if not unchanged:
                raise Failure("setup-error", f"source manifest changed while staging: {name}")


def build_info(raw):
    info = parsed_json(raw, "go version BuildInfo")
    if not isinstance(info, dict) or not isinstance(info.get("GoVersion"), str) or not info["GoVersion"]:
        raise Failure("parse-error", "BuildInfo has no observed Go version")
    if not isinstance(info.get("Path"), str) or not info["Path"] or not isinstance(info.get("Main"), dict):
        raise Failure("parse-error", "BuildInfo does not describe a Go executable")
    dependencies = info.get("Deps")
    if dependencies is not None and not isinstance(dependencies, list):
        raise Failure("parse-error", "BuildInfo dependencies are not an array")
    # Go omits empty Module fields, including the original Sum for a replaced dependency.
    for dependency in dependencies or []:
        if not isinstance(dependency, dict) or not isinstance(dependency.get("Path"), str) or not dependency["Path"] or any(
            key in dependency and not isinstance(dependency[key], str) for key in ("Version", "Sum")
        ):
            raise Failure("parse-error", "BuildInfo dependency is malformed")
        replacement = dependency.get("Replace")
        if replacement is not None and (not isinstance(replacement, dict) or not isinstance(replacement.get("Path"), str) or not replacement["Path"] or any(
            key in replacement and not isinstance(replacement[key], str) for key in ("Version", "Sum")
        )):
            raise Failure("parse-error", "BuildInfo replacement is malformed")
    return info


def inspect_image(args, candidate, out, report):
    binaries = args.binary
    required, absent = set(args.require_sdk), set(args.no_sdk)
    if not args.image or args.image.startswith("-") or args.image != args.image.strip():
        raise Failure("invalid-invocation", "--image must identify one loaded image", 64)
    if len(binaries) != len(set(binaries)) or required & absent or not (required | absent).issubset(binaries):
        raise Failure("invalid-invocation", "SDK policies must annotate distinct listed binaries without conflict", 64)
    for binary in binaries:
        path = PurePosixPath(binary)
        if not path.is_absolute() or str(path) != binary or ".." in path.parts or binary.startswith("//") or binary == "/":
            raise Failure("invalid-invocation", "binary paths must be canonical absolute image paths", 64)
    identity = parsed_json(run(["docker", "image", "inspect", args.image], out / "image-inspect"), "Docker image identity")
    if not isinstance(identity, list) or len(identity) != 1 or not isinstance(identity[0], dict):
        raise Failure("parse-error", "Docker must report exactly one image")
    image_id = identity[0].get("Id")
    if not isinstance(image_id, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", image_id):
        raise Failure("parse-error", "Docker image identity has no full content ID")
    report["image"] = {"requested": args.image, "id": image_id, "metadata": identity[0]}
    write_json(out / "image-inspect.json", identity)
    report["binaries"], report["refusals"] = [], []
    cidfile = out / "container.cid"
    if cidfile.exists():
        raise Failure("invalid-invocation", "evidence already contains a container ID", 64)
    try:
        run(["docker", "create", "--cidfile", str(cidfile), image_id], out / "container-create")
        container = cidfile.read_text().strip()
        if not re.fullmatch(r"[0-9a-f]{64}", container):
            raise Failure("parse-error", "Docker did not record a full container ID")
        report["container_id"] = container
        for index, image_path in enumerate(binaries):
            evidence = out / "binaries" / f"{index:03d}"
            evidence.mkdir(parents=True)
            binary = evidence / "binary"
            observation = {"image_path": image_path, "evidence": str(evidence.relative_to(out)),
                           "sdk_policy": "required" if image_path in required else "absent" if image_path in absent else "observed"}
            report["binaries"].append(observation)
            run(["docker", "cp", "-L", f"{container}:{image_path}", str(binary)], evidence / "extract")
            if not binary.is_file() or binary.is_symlink():
                raise Failure("setup-error", f"extracted path is not a regular binary: {image_path}")
            observation["sha256"] = sha256(binary)
            raw = run(["go", "version", "-m", "-json", str(binary)], evidence / "build-info")
            info = build_info(raw)
            write_json(evidence / "build-info.json", info)
            observation["build_info"] = info
            dependencies = info.get("Deps") or []
            nats = [dependency for dependency in dependencies if dependency["Path"] == NATS]
            alternate = [dependency for dependency in dependencies if dependency["Path"] == candidate["replacement_path"]]
            observation["nats"] = {"present": bool(nats or alternate), "dependencies": nats, "alternate_imports": alternate}
            reasons = []
            if alternate:
                reasons.append("candidate imported without original NATS import identity")
            if image_path in required and not nats:
                reasons.append("required NATS dependency is absent")
            if image_path in absent and (nats or alternate):
                reasons.append("NATS dependency must be absent")
            if len(nats) > 1:
                reasons.append("multiple original NATS dependency observations")
            for dependency in nats:
                replacement = dependency.get("Replace") or {}
                if (dependency.get("Version") != candidate["required_version"]
                    or replacement.get("Path") != candidate["replacement_path"]
                    or replacement.get("Version") != candidate["replacement_version"]
                    or replacement.get("Sum") != candidate["sum"]
                    or replacement.get("Replace") is not None):
                    reasons.append("observed NATS source does not match exact candidate replacement")
            report["refusals"].extend({"image_path": image_path, "reason": reason} for reason in reasons)
    finally:
        primary = sys.exc_info()[1]
        if cidfile.exists():
            try:
                container = cidfile.read_text().strip()
                if not re.fullmatch(r"[0-9a-f]{64}", container):
                    raise Failure("parse-error", "cannot clean container with malformed owned ID")
                run(["docker", "rm", "-f", container], out / "container-remove")
                report["container_removed"] = True
            except (Failure, OSError) as error:
                if primary is not None:
                    report["primary_error"] = primary.record() if isinstance(primary, Failure) else {"detail": str(primary)}
                raise Failure("cleanup-error", f"cannot remove own container: {error}") from error
    if report["refusals"]:
        source_refusal("final image binary source selection refused; see refusals and observed BuildInfo")


def main(argv=None):
    parser = Parser(description=__doc__)
    commands = parser.add_subparsers(dest="operation", required=True, parser_class=Parser)
    for operation in ("stage", "inspect"):
        subparser = commands.add_parser(operation)
        subparser.add_argument("--candidate-json", required=True)
        subparser.add_argument("--out", required=True)
        if operation == "stage":
            subparser.add_argument("--source", required=True)
            subparser.add_argument("--dest", required=True)
        else:
            subparser.add_argument("--image", required=True)
            subparser.add_argument("--binary", action="append", required=True)
            subparser.add_argument("--require-sdk", action="append", default=[])
            subparser.add_argument("--no-sdk", action="append", default=[])
    report, out = {}, None
    try:
        args = parser.parse_args(argv)
        report["operation"] = args.operation
        try:
            candidate = candidate_from_json(args.candidate_json)
        except Failure as error:
            if error.kind == "parse-error":
                raise Failure("invalid-invocation", str(error), 64) from error
            raise
        report["candidate"] = candidate
        proposed_out = Path(args.out).resolve()
        if args.operation == "stage":
            source = Path(args.source).resolve()
            if proposed_out == source or proposed_out.is_relative_to(source) or source.is_relative_to(proposed_out):
                raise Failure("invalid-invocation", "evidence and source must not overlap", 64)
        if proposed_out.exists() and not proposed_out.is_dir():
            raise Failure("invalid-invocation", "--out must be an evidence directory", 64)
        proposed_out.mkdir(parents=True, exist_ok=True)
        out = proposed_out
        report["evidence"] = str(out)
        (out / "candidate.json").write_text(args.candidate_json)
        report["candidate_json_sha256"] = hashlib.sha256(args.candidate_json.encode()).hexdigest()
        if args.operation == "stage":
            stage(args, candidate, out, report)
        else:
            inspect_image(args, candidate, out, report)
        report.update(status="ok", exit_code=0)
    except Failure as error:
        report.update(status="error", exit_code=error.exit_code, error=error.record())
    except (OSError, ValueError, UnicodeError, zipfile.BadZipFile) as error:
        report.update(status="error", exit_code=1, error={"kind": "setup-error", "detail": str(error)})
    except KeyboardInterrupt:
        report.update(status="error", exit_code=130, error={"kind": "interrupted", "detail": "inspection or staging interrupted"})
    if out is not None:
        try:
            write_json(out / "report.json", report)
        except OSError as error:
            report.update(status="error", exit_code=1, error={"kind": "evidence-error", "detail": str(error)})
    receipt = {key: report[key] for key in ("operation", "status", "exit_code", "evidence", "context", "error") if key in report}
    print(json.dumps(receipt, sort_keys=True), file=sys.stdout if report["exit_code"] == 0 else sys.stderr)
    return report["exit_code"]


if __name__ == "__main__":
    sys.exit(main())
