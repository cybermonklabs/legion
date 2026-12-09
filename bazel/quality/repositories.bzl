"""Invocation-local committed facts, imported with ordinary Bazel watches.

Prepare with //tools/bazelci/cmd/lint-inputs collect, then pass
--repo_env=LEGION_LINT_INPUTS_DIR. This is local/configure state, not a
reproducible repository-contents-cache result. DIR never enters any imported file.

Each declared file is watched and linked, never read into memory: the facts hold every committed
blob and the whole committed tree as tree.tar, which a Starlark read of each file would hold in
Bazel's heap. A watched file that changes refetches this repository, and an action keys on the
linked file's content and its path in this repository, not on DIR.
"""

_PURPOSES = ["census", "shellcheck", "boundary", "sources", "tree", "provenance"]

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
    groups = {name: [] for name in _PURPOSES}
    for item in manifest["files"]:
        path = item["path"]
        source = root.get_child(path)
        rctx.watch(source)
        if not source.exists or source.is_dir:
            _unprepared(rctx, "declared input is absent: " + path)
            return
        rctx.symlink(source, path)
        for purpose in item["purposes"]:
            groups[purpose].append(path)
    _build(rctx, groups)

lint_inputs = repository_rule(
    implementation = _lint_inputs_impl,
    local = True,
    configure = True,
    doc = "Watched committed facts imported into stable per-check filegroups. Missing preparation fails only at execution.",
)
