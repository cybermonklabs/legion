"""Checksum-pinned source inputs for the worker's third-party notices."""

def _docker_args(text):
    args = {}
    for line in text.splitlines():
        if line.startswith("FROM "):
            break
        if line.startswith("ARG ") and "=" in line:
            key, _, value = line.removeprefix("ARG ").partition("=")
            args[key] = value.strip()
    return args

def _github_pin(pin):
    repo, _, version = pin.removeprefix("github:").partition("@")
    if not repo or not version:
        fail("expected a GitHub tool pin, got %s" % pin)
    return (repo, "v" + version)

# Bazel's own downloader gives eight attempts inside about fourteen seconds against a sustained
# 5xx, which is below the floor every retry of this repository's CI keeps: at least five attempts,
# the last starting at least 120 seconds after the first. Neither
# --http_connector_retry_max_timeout nor --experimental_repository_downloader_retries moves that,
# so the ladder is here, on the same 10/20/40/80 waits the Dockerfiles' retry() uses. A warm
# repository cache answers from disk and reaches none of this.
#
# The sha256 stays on the call. Bazel consults the repository cache only for a download that names
# an expected checksum, and the release job restores that cache, so taking it off to read the
# digest from the return instead cost every fresh job its cache hits. That means an answer no
# retry changes cannot be told from a transient one here: ctx.download reports success or failure
# alone, it takes no timeout, and a separate HEAD is its own request that can disagree with the GET
# beside it. So a refused source spends the ladder before it fails. See the pull request for the
# measurements and for what that leaves open against R1's one-attempt check.
_WAITS = [10, 20, 40, 80]

def _download(ctx, url, output, sha256):
    for attempt in range(len(_WAITS) + 1):
        if ctx.download(
            url = url,
            output = output,
            sha256 = sha256,
            # A new ref must prove its bytes even when the old ref used the same digest.
            canonical_id = url,
            allow_fail = True,
        ).success:
            return
        if attempt < len(_WAITS):
            ctx.execute(["sleep", str(_WAITS[attempt])], timeout = _WAITS[attempt] + 10)
    fail("worker notice source did not download after %d attempts: %s" % (len(_WAITS) + 1, url))

# One reading of the pins, shared by the rule that downloads the sources and the rule that
# only lists them, so the list has a single definition.
def _notice_sources(ctx):
    pins = _docker_args(ctx.read(ctx.attr.dockerfile))
    cli_manifest = json.decode(ctx.read(ctx.attr.codegraph_install))
    cli_version = cli_manifest["dependencies"]["@colbymchenry/codegraph"]
    node = ctx.path(ctx.attr.codegraph_install).dirname.get_child("node_modules/@colbymchenry/codegraph-linux-x64/node")
    ctx.watch(node)
    reported = ctx.execute([node, "--version"], timeout = 10)
    if reported.return_code:
        fail("cannot read the bundled Node version: %s" % reported.stderr)
    node_version = reported.stdout.strip()
    if not node_version.startswith("v"):
        fail("invalid bundled Node version: %s" % node_version)

    # Tool pins cover binaries or archives, not these raw source files.
    sources = [
        (("astral-sh/uv", pins["UV_VERSION"]), [
            ("Cargo.lock", "uv-Cargo.lock", "3fd592a70bd1c1a83efd3f9191945e57243f26b34a241fe8d4182b5c04258a1b"),
            ("LICENSE-APACHE", "uv-LICENSE-APACHE", "c71d239df91726fc519c6eb72d318ec65820627232b2f796219e87dcf35d0ab4"),
            ("LICENSE-MIT", "uv-LICENSE-MIT", "860e3d7a86b84e6a7012c7a635fc64df475cebc6cce34dfeb73a5982ec58176c"),
        ]),
        (("aws/aws-cli", pins["AWS_CLI_VERSION"]), [
            ("LICENSE.txt", "aws-cli-LICENSE.txt", "9b3a0d5c384b013bfc56f2f265afdbbe5c2fb674b1d6ee54190d235f284a1af0"),
        ]),
        (("bazelbuild/bazel", pins["BAZEL_VERSION"]), [
            ("LICENSE", "bazel-LICENSE", "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"),
            ("maven_install.json", "bazel-maven_install.json", "73f376b5837fa1bdf89ba1d0ee1d7c4817689be379ce454c3bfb31840ea1f7a7"),
            ("third_party/BUILD", "bazel-third_party.BUILD", "09d82629d45c9934000c78a549ce007f9fb5ac1cf3e8eafc8428194e7629ed39"),
        ]),
        (("bazelbuild/bazelisk", "v" + pins["BAZELISK_VERSION"]), [
            ("LICENSE", "bazelisk-LICENSE", "c71d239df91726fc519c6eb72d318ec65820627232b2f796219e87dcf35d0ab4"),
            ("go.mod", "bazelisk-go.mod", "94f12bc8b4c580a527858f0fa923fa891cd0ce1c4790644b8fcb759db8c02db3"),
        ]),
        (("cli/cli", "v" + pins["GH_TOOL"].removeprefix("gh@")), [
            ("LICENSE", "gh-LICENSE", "6da4adc42392c8485e40b4251c7e332fc3352df1947c9ffade71dd60b14a7a4f"),
        ]),
        (("colbymchenry/codegraph", "v" + cli_version), [
            ("LICENSE", "codegraph-LICENSE", "e6d98f98c666bebe065ac2492a0a19232cc318d4d67bac3ca42ffb77bacc8809"),
        ]),
        (_github_pin(ctx.read(ctx.attr.omp_pin).strip()), [
            ("LICENSE", "omp-LICENSE", "16c45f9d667442781f03fa198914cc39abcaa48ec5ed8f644643e554ca2fbf63"),
            ("packages/coding-agent/THIRD-PARTY-NOTICES.txt", "omp-coding-agent-THIRD-PARTY-NOTICES.txt", "c8bdf2c6601a5af7dc96bf6e9ad0f49c459402a7606943c9ed64c1d81760ecc2"),
            ("packages/natives/THIRD-PARTY-NOTICES.txt", "omp-natives-THIRD-PARTY-NOTICES.txt", "0c06e833121d4d82a8c656d165d8a44080a13cb3169914edcf66c95b8c9fe476"),
        ]),
        (_github_pin(pins["WATCHMAN_TOOL"]), [
            (".github/workflows/linux.yml", "watchman-linux.yml", "4ed99db2160c12f6f92e4a6215aaef355ff9a263f0c24a6c06bb1184d3152340"),
            ("LICENSE", "watchman-LICENSE", "2d4c3d00d67067461412a2d9a2f3f8b7b9cda62b3db501e4b6844ccf35c949aa"),
        ]),
        (_github_pin(pins["GH_STACK_TOOL"]), [
            ("LICENSE", "gh-stack-LICENSE", "2510b446bc1f0cf9702453075d20cd88631e20e5642658edb7325d9c1eb534f7"),
            ("go.mod", "gh-stack-go.mod", "a9e4f9309c6846f512b8bbb1771f77eeea878f36c7e225db4ff2609d75aa4618"),
        ]),
        (("golang/go", "go" + pins["GO_VERSION"]), [
            ("LICENSE", "go-LICENSE", "911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad"),
        ]),
        (("golang/tools", "gopls/v" + pins["GOPLS_VERSION"]), [
            ("LICENSE", "gopls-LICENSE", "911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad"),
            ("gopls/go.mod", "gopls-go.mod", "e8ab710ab2c8907a9bc0c1430830831f055848c7d055bf3892f8c4be31650df9"),
        ]),
        (("jdx/mise", pins["MISE_VERSION"]), [
            ("Cargo.lock", "mise-Cargo.lock", "c175ee27283056f3e70debc71a3aca6a9d8b7729948d1ffa2947e58d4a1fa9c3"),
            ("LICENSE", "mise-LICENSE", "4d22d6f9222adef0a45ef895bfdd6f71d6394b1784b1001a4bebb4298b8ddc69"),
        ]),
        (("kubernetes/kubernetes", "v" + pins["KUBECTL_VERSION"]), [
            ("LICENSE", "kubectl-LICENSE", "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"),
            ("go.mod", "kubectl-go.mod", "e37566db65dc7333b9b58ac0ef64295cbbe3a3b18071ccfa9397342bbd20294b"),
        ]),
        (("mikefarah/yq", "v" + pins["YQ_VERSION"]), [
            ("LICENSE", "yq-LICENSE", "697db34dabb21562fe84487a2ccd031fbd45382b89c2cbdec8ef31682c486040"),
            ("go.mod", "yq-go.mod", "70508eedc4ce4e317eda2257d757ed32a50fef364f29424245aea0c9bd831a27"),
        ]),
        (("nodejs/node", node_version), [
            ("LICENSE", "codegraph-node-LICENSE", "5888dbb9a1d2b18f2c3e6c5f6af1b39de658372b402a0577b002777f14c62ace"),
        ]),
        (("oven-sh/bun", "bun-v" + pins["BUN_VERSION"]), [
            ("LICENSE.md", "bun-LICENSE.md", "362fe32c954ec829240bd7429c53d705eef08c6bfa45ffc2d02005f857cba4dd"),
        ]),
        (_github_pin(pins["JJ_TOOL"]), [
            ("Cargo.lock", "jj-Cargo.lock", "692fcec4249a3a4fa79e54291c4b4475a0a2a357be9b80b0873b1a09a4668d96"),
            ("LICENSE", "jj-LICENSE", "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"),
        ]),
        (("vercel-labs/agent-browser", "v" + pins["AGENT_BROWSER_VERSION"]), [
            ("cli/Cargo.lock", "agent-browser-Cargo.lock", "304119a2331605c9c78e9565414a9d68aeb66c8a1cb7026ac8f04c1dd1410fa5"),
            ("cli/src/native/react/installHook.js", "agent-browser-installHook.js", "0f76517ae59068da5aa0e80dce8eb5ed1ced20173489a7830276afc2e3e5c581"),
            ("pnpm-lock.yaml", "agent-browser-pnpm-lock.yaml", "ec845b230dfe9a24acb3a4bb8ca99c23c1c00cc8cc05e68fc68aac4930a85d29"),
        ]),
    ]
    return node_version, sources

def _worker_notice_sources_impl(ctx):
    node_version, sources = _notice_sources(ctx)
    files = ["codegraph-node-version"]
    ctx.file(files[0], node_version + "\n", executable = False)
    for (repo, ref), entries in sources:
        for path, output, sha256 in entries:
            url = "https://raw.githubusercontent.com/%s/%s/%s" % (repo, ref, path)
            if len(sha256) != 64:
                fail("worker notice source requires a SHA-256: " + url)
            files.append(output)
            _download(ctx, url, output, sha256)
    ctx.file("BUILD.bazel", """
load("@rules_pkg//pkg:mappings.bzl", "pkg_attributes", "pkg_files")
pkg_files(
    name = "files",
    srcs = %s,
    attributes = pkg_attributes(mode = "0644"),
    visibility = ["//visibility:public"],
)
""" % json.encode(files))

def _worker_notice_manifest_impl(ctx):
    _node_version, sources = _notice_sources(ctx)
    entries = []
    for (repo, ref), items in sources:
        for path, output, sha256 in items:
            entries.append({
                "url": "https://raw.githubusercontent.com/%s/%s/%s" % (repo, ref, path),
                "sha256": sha256,
                "output": output,
                # --distdir matches a file by the URL's basename, and these sources collide on
                # it: several pins carry a LICENSE or a Cargo.lock, and one pin carries two
                # THIRD-PARTY-NOTICES.txt of different content. The output name is unique by
                # construction, so one directory per output is the only collision-free key.
                "distdir": output,
            })
    ctx.file("manifest.json", json.encode(entries))
    ctx.file("BUILD.bazel", 'exports_files(["manifest.json"])')

worker_notice_manifest = repository_rule(
    implementation = _worker_notice_manifest_impl,
    attrs = {
        "codegraph_install": attr.label(allow_single_file = True, mandatory = True),
        "dockerfile": attr.label(allow_single_file = True, mandatory = True),
        "omp_pin": attr.label(allow_single_file = True, mandatory = True),
    },
)

worker_notice_sources = repository_rule(
    implementation = _worker_notice_sources_impl,
    attrs = {
        "codegraph_install": attr.label(allow_single_file = True, mandatory = True),
        "dockerfile": attr.label(allow_single_file = True, mandatory = True),
        "omp_pin": attr.label(allow_single_file = True, mandatory = True),
    },
)
