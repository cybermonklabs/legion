"""Invocation-local committed facts, copied with watched existence, membership and bytes.

Prepare with //tools/bazelci/cmd/lint-inputs collect, then pass
--repo_env=LEGION_LINT_INPUTS_DIR. This is local/configure state, not a
reproducible repository-contents-cache result. No source path enters a copy.
"""

_PURPOSES = ["census", "shellcheck", "boundary", "sources", "provenance"]
_PATH_BYTES = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-/"

def _build(rctx, groups):
    lines = ['package(default_visibility = ["//visibility:public"])']
    for name in _PURPOSES:
        lines.append("filegroup(name = %r, srcs = %r)" % (name, sorted(groups[name])))
    lines.append("exports_files(%r)" % sorted({path: True for paths in groups.values() for path in paths}.keys()))
    rctx.file("BUILD.bazel", "\n".join(lines) + "\n", executable = False)

def _unprepared(rctx, reason):
    path = "preparation-error.json"
    rctx.file(path, json.encode({"schema": 1, "preparation_error": reason}) + "\n", executable = False)
    _build(rctx, {name: [path] for name in _PURPOSES})

def _valid_path(path):
    return type(path) == "string" and path and not path.startswith("/") and all([part and part not in (".", "..") for part in path.split("/")]) and all([c in _PATH_BYTES for c in path.elems()])

def _lint_inputs_impl(rctx):
    directory = rctx.getenv("LEGION_LINT_INPUTS_DIR", "")
    if not directory:
        _unprepared(rctx, "LEGION_LINT_INPUTS_DIR is unset. Run lint-inputs collect before execution")
        return
    if not directory.startswith("/"):
        _unprepared(rctx, "LEGION_LINT_INPUTS_DIR must be absolute")
        return
    root = rctx.path(directory)
    rctx.watch(root)
    if not root.exists or not root.is_dir:
        _unprepared(rctx, "committed lint facts directory is absent")
        return
    root = root.realpath
    index = root.get_child("inputs.json")
    rctx.watch(index)
    if not index.exists:
        _unprepared(rctx, "inputs.json is absent. Run lint-inputs collect before execution")
        return
    manifest = json.decode(rctx.read(index, watch = "yes"))
    if type(manifest) != "dict" or manifest.get("schema") != 1 or type(manifest.get("files")) != "list":
        _unprepared(rctx, "inputs.json is not a schema 1 path manifest")
        return
    groups = {name: [] for name in _PURPOSES}
    seen = {}
    # Validate the whole path set before importing any bytes. Watch missing paths too.
    for item in manifest["files"]:
        if type(item) != "dict" or not _valid_path(item.get("path")) or type(item.get("purposes")) != "list" or not item["purposes"]:
            _unprepared(rctx, "inputs.json contains an invalid path or purpose")
            return
        path = item["path"]
        if path in seen or any([purpose not in _PURPOSES for purpose in item["purposes"]]):
            _unprepared(rctx, "inputs.json contains a duplicate path or unknown purpose")
            return
        seen[path] = True
        source = root.get_child(path)
        rctx.watch(source)
        if not source.exists or source.is_dir or str(source.realpath) != str(source):
            _unprepared(rctx, "declared input is absent, a directory or an external symlink: " + path)
            return
        for purpose in item["purposes"]:
            groups[purpose].append(path)
    for name in _PURPOSES:
        required = name + ".json"
        if required not in groups[name]:
            _unprepared(rctx, "inputs.json omits required projection " + required)
            return
    for item in manifest["files"]:
        path = item["path"]
        rctx.file(path, rctx.read(root.get_child(path), watch = "yes"), executable = False, legacy_utf8 = False)
    _build(rctx, groups)

lint_inputs = repository_rule(
    implementation = _lint_inputs_impl,
    local = True,
    configure = True,
    doc = "Watched committed facts imported into stable per-check filegroups. Missing preparation fails only at execution.",
)
