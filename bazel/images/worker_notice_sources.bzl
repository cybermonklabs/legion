"""Checksum-pinned source inputs for the worker's third-party notices."""

_NOTICE_PINS = {
    "AGENT_BROWSER_VERSION": "0.45.0",
    "AWS_CLI_VERSION": "2.38.4",
    "BAZELISK_VERSION": "1.31.0",
    "BAZEL_VERSION": "8.9.0",
    "BUN_VERSION": "1.4.4",
    "GH_STACK_TOOL": "github:github/gh-stack@0.3.0",
    "GH_TOOL": "gh@2.98.0",
    "GOPLS_VERSION": "0.23.0",
    "GO_VERSION": "1.27.5",
    "JJ_TOOL": "github:sjawhar/jj@0.48.0-sami.20261222-110855",
    "KUBECTL_VERSION": "1.35.9",
    "MISE_VERSION": "v2026.8.12",
    "UV_VERSION": "0.13.5",
    "WATCHMAN_TOOL": "github:facebook/watchman@2026.12.14.00",
    "YQ_VERSION": "4.54.1",
}

_JSDELIVR_SOURCES = (
    ("astral-sh/uv", "LICENSE-APACHE"),
    ("bazelbuild/bazel", "LICENSE"),
    ("github/gh-stack", "go.mod"),
    ("kubernetes/kubernetes", "LICENSE"),
    ("oven-sh/bun", "LICENSE.md"),
)

def _github_pin(pin):
    repo, _, version = pin.removeprefix("github:").partition("@")
    if not repo or not version:
        fail("expected a GitHub tool pin, got %s" % pin)
    return (repo, "v" + version)

_FETCH_MAX_TIME = 30

def _download(ctx, urls, output, sha256):
    if ctx.download(
        url = "file://%s" % ctx.path("cache-lookup-only/" + urls[0].rpartition("/")[2]),
        output = output,
        sha256 = sha256,
        canonical_id = urls[0],
        allow_fail = True,
    ).success:
        return
    ctx.file("download-enabled", "", executable = False)
    ctx.download(url = "file://%s" % ctx.path("download-enabled"), output = "download-enabled.copy")
    fetched = output + ".fetched"
    attempt = len(urls) * (_FETCH_MAX_TIME + 10) + 5
    result = ctx.execute(
        ["sh", ctx.path(ctx.attr._fetch), str(_FETCH_MAX_TIME), ctx.path(fetched), output] + urls,
        timeout = 5 * (attempt + 5) + 150 + 30,
        quiet = False,
    )
    if result.return_code:
        fail("worker notice source did not download from any of: " + " ".join(urls))
    ctx.download(
        url = "file://%s" % ctx.path(fetched),
        output = output,
        sha256 = sha256,
        canonical_id = urls[0],
    )
    ctx.delete(fetched)

def _worker_notice_sources_impl(ctx):
    pins = _NOTICE_PINS
    cli_manifest = json.decode(ctx.read(ctx.attr.codegraph_install))
    cli_version = cli_manifest["dependencies"]["@colbymchenry/codegraph"]
    node = ctx.path(ctx.attr.codegraph_install).dirname.get_child("node_modules/@colbymchenry/codegraph-linux-x64/node")
    ctx.watch(node)
    ctx.watch(ctx.attr._fetch)
    ctx.watch(ctx.attr._retry)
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
            ("packages/coding-agent/THIRD-PARTY-NOTICES.txt", "omp-coding-agent-THIRD-PARTY-NOTICES.txt", "4273f92b841e470a7c515666390ec7a773c06e9a0121f7957c4a90a26cd551a0"),
            ("packages/natives/THIRD-PARTY-NOTICES.txt", "omp-natives-THIRD-PARTY-NOTICES.txt", "1e74760fa93b350af411c17bb76d42309140de765a594a6b6f6cab0f8dd27f5d"),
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
    files = ["codegraph-node-version", "worker-notice-pins"]
    ctx.file("codegraph-node-version", node_version + "\n", executable = False)
    ctx.file(
        "worker-notice-pins",
        "\n".join(["%s=%s" % (name, pins[name]) for name in sorted(pins)]) + "\n",
        executable = False,
    )
    for (repo, ref), entries in sources:
        for path, output, sha256 in entries:
            url = "https://raw.githubusercontent.com/%s/%s/%s" % (repo, ref, path)
            if len(sha256) != 64:
                fail("worker notice source requires a SHA-256: " + url)
            urls = [url]
            if (repo, path) in _JSDELIVR_SOURCES:
                urls.append("https://cdn.jsdelivr.net/gh/%s@%s/%s" % (repo, ref, path))
            files.append(output)
            _download(ctx, urls, output, sha256)
    ctx.file("BUILD.bazel", """
load("@rules_pkg//pkg:mappings.bzl", "pkg_attributes", "pkg_files")
pkg_files(
    name = "files",
    srcs = %s,
    attributes = pkg_attributes(mode = "0644"),
    visibility = ["//visibility:public"],
)
""" % json.encode(files))

worker_notice_sources = repository_rule(
    implementation = _worker_notice_sources_impl,
    attrs = {
        "codegraph_install": attr.label(allow_single_file = True, mandatory = True),
        "omp_pin": attr.label(allow_single_file = True, mandatory = True),
        "_fetch": attr.label(default = Label("//bazel/images:fetch-notice.sh"), allow_single_file = True),
        "_retry": attr.label(default = Label("//:.github/scripts/ci-retry.sh"), allow_single_file = True),
    },
)
