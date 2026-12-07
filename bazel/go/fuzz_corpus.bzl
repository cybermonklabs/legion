"""go_fuzz_corpus: the Go fuzz corpus a fuzz target keeps in Go's build cache, as a repository.

A run of `go test -fuzz` reads its target's corpus from <GOCACHE>/fuzz/<import path>/<target>,
beside the seeds under testdata/fuzz, and writes each new interesting input there. A test that
fuzzes from a corpus restored onto the machine holds this repository's files in its data, so the
corpus is an input of the test: a cached result is keyed on the corpus it ran with, and another
corpus runs the test again.

The directory read is the target's under <cache>/go-build/fuzz, where <cache> is $XDG_CACHE_HOME,
else $HOME/.cache: the GOCACHE `go env GOCACHE` names with GOCACHE unset (Go's os.UserCacheDir),
whatever GOCACHE the caller exports. That is the path the fuzz corpus family of
.github/workflows/ci-job-formal-models.yaml saves and ci.yaml's shard job restores
(.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families). Where no corpus was restored, the
directory is absent and the repository holds an empty corpus, zero inputs, as the formal-models
leg fuzzed on a restore miss from an empty fuzz directory: the count of inputs is part of the key
as the inputs are. The rule watches the directory, whether or not it exists, so a restore that
brings a corpus fetches the repository again and gives the test a key of its own.

The repository holds a copy of each input under corpus/, byte for byte, and `.root`, one line
`<import path> <target> <count of inputs>`; its filegroup `root` is .root with the inputs in its
runfiles, which a test names by its runfiles path (tests/models/models.sh).
"""

# The bytes an input's name may hold: Go names each input of the cache by a hash of its contents,
# and a label holds these alone without escaping.
_NAME_BYTES = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-"

def _go_fuzz_corpus_impl(rctx):
    cache = rctx.getenv("XDG_CACHE_HOME", "")
    if not cache:
        home = rctx.getenv("HOME", "")
        if not home:
            fail("go_fuzz_corpus %s: neither XDG_CACHE_HOME nor HOME is set, so no Go build cache is named" % rctx.attr.name)
        cache = home + "/.cache"
    where = "%s/go-build/fuzz/%s/%s" % (cache, rctx.attr.importpath, rctx.attr.fuzz)
    directory = rctx.path(where)
    rctx.watch(directory)
    inputs = 0
    if directory.exists and directory.is_dir:
        rctx.watch_tree(directory)
        for entry in directory.readdir():
            if entry.is_dir:
                continue
            name = entry.basename
            if [c for c in name.elems() if c not in _NAME_BYTES]:
                fail("go_fuzz_corpus %s: %s holds %s, a name Go gives no input of its cache" % (rctx.attr.name, where, name))
            rctx.file("corpus/" + name, rctx.read(entry), executable = False, legacy_utf8 = False)
            inputs += 1
    elif directory.exists:
        fail("go_fuzz_corpus %s: %s is no directory, so no fuzz corpus can be read there" % (rctx.attr.name, where))
    rctx.file(".root", "%s %s %d\n" % (rctx.attr.importpath, rctx.attr.fuzz, inputs), executable = False)
    rctx.file("BUILD.bazel", _BUILD, executable = False)

_BUILD = """package(default_visibility = ["//visibility:public"])

# Every input of the corpus, which the filegroup below holds in its runfiles.
filegroup(
    name = "files",
    srcs = glob(
        ["corpus/*"],
        allow_empty = True,
    ),
)

# .root, which names the import path, the target and the count of inputs, with the inputs beside it.
filegroup(
    name = "root",
    srcs = [".root"],
    data = [":files"],
)
"""

go_fuzz_corpus = repository_rule(
    implementation = _go_fuzz_corpus_impl,
    attrs = {
        "fuzz": attr.string(mandatory = True, doc = "The fuzz target, such as FuzzAirlock."),
        "importpath": attr.string(mandatory = True, doc = "The import path of the target's package."),
    },
    doc = "A copy of the Go fuzz corpus the GOCACHE Go defaults to holds for one fuzz target.",
)
