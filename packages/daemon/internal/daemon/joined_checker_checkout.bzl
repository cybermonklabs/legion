def _git(rctx, git, *args):
    return rctx.execute(
        [git] + list(args),
        environment = {"GIT_NO_LAZY_FETCH": "1", "GIT_NO_REPLACE_OBJECTS": "1"},
        working_directory = str(rctx.workspace_root),
    )

def _git_value(rctx, git, *args):
    result = _git(rctx, git, *args)
    if result.return_code:
        fail("joined checker checkout: git %s: %s" % (" ".join(args), result.stderr.strip()))
    return result.stdout.strip()

def _git_path(rctx, git, name):
    return rctx.path(_git_value(rctx, git, "rev-parse", "--path-format=absolute", "--git-path", name))

def _checkout_impl(rctx):
    git = rctx.which("git")
    commit = ""
    tree = ""
    git_dir = rctx.workspace_root.get_child(".git")
    rctx.watch(git_dir)
    if git and git_dir.exists:
        head = rctx.read(_git_path(rctx, git, "HEAD"), watch = "yes").strip()
        if head.startswith("ref: "):
            rctx.watch(_git_path(rctx, git, head.removeprefix("ref: ")))
            rctx.watch(_git_path(rctx, git, "packed-refs"))
        commit = _git_value(rctx, git, "rev-parse", "--verify", "HEAD^{commit}")
        tree = _git_value(rctx, git, "rev-parse", "--verify", commit + "^{tree}")
    rctx.file("BUILD.bazel", "", executable = False)
    rctx.file("identity.bzl", "COMMIT = %r\nTREE = %r\n" % (commit, tree), executable = False)

joined_checker_checkout = repository_rule(implementation = _checkout_impl, local = True)
