"""The checksummed release files worker.Dockerfile unpacks, fetched before the test."""

def _asset(repo, tag, name):
    return "https://github.com/%s/releases/download/%s/%s" % (repo, tag, name)

def _github_pin(pin):
    repo, sep, version = pin[len("github:"):].partition("@")
    if not pin.startswith("github:") or not sep or not version or repo.count("/") != 1 or ".." in pin:
        fail("not a GitHub release pin: %s" % pin)
    return repo, "v" + version

def _worker_image_assets_impl(rctx):
    args = {}
    for line in rctx.read(rctx.attr.dockerfile).splitlines():
        if line.startswith("ARG "):
            key, sep, value = line[4:].partition("=")
            if sep and key not in args:
                args[key] = value

    omp, omp_tag = _github_pin(rctx.read(rctx.attr.omp_pin).strip())
    jj, jj_tag = _github_pin(args["JJ_TOOL"])
    watchman, watchman_tag = _github_pin(args["WATCHMAN_TOOL"])
    stack, stack_tag = _github_pin(args["GH_STACK_TOOL"])
    gh_pin = args["GH_TOOL"]
    if not gh_pin.startswith("gh@") or not gh_pin[3:]:
        fail("not a gh release pin: %s" % gh_pin)
    gh = gh_pin[3:]
    mise = args["MISE_VERSION"]
    bazel = args["BAZEL_VERSION"]
    uv = args["UV_VERSION"]
    node = args["NODE_VERSION"]
    go = args["GO_VERSION"]
    aws = args["AWS_CLI_VERSION"]
    kubectl = args["KUBECTL_VERSION"]
    yq = args["YQ_VERSION"]
    gcloud = args["GCLOUD_VERSION"]
    agent_browser = args["AGENT_BROWSER_VERSION"]
    musl = args["MUSL_VERSION"]
    tar = args["TAR_VERSION"]
    orig = "tar_%s.orig.tar.xz" % tar.split("-")[0]
    debian = "tar_%s.debian.tar.xz" % tar
    launchpad = "https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/" + tar
    snapshot = "https://snapshot.ubuntu.com/ubuntu/%s/pool/main/t/tar" % args["UBUNTU_SNAPSHOT"]
    archive = "https://archive.ubuntu.com/ubuntu/pool/main/t/tar"
    downloads = {
        "worker-tools/mise.tar.gz": ("MISE_SHA256", [_asset("jdx/mise", mise, "mise-%s-linux-x64.tar.gz" % mise)]),
        "worker-tools/omp.tar.gz": ("OMP_SHA256", [_asset(omp, omp_tag, "omp-%s-linux-x64.tar.gz" % omp_tag)]),
        "worker-tools/jj.tar.gz": ("JJ_SHA256", [_asset(jj, jj_tag, "jj-%s-x86_64-unknown-linux-musl.tar.gz" % jj_tag)]),
        "worker-tools/watchman.zip": ("WATCHMAN_SHA256", [_asset(watchman, watchman_tag, "watchman-%s-linux.zip" % watchman_tag)]),
        "worker-tools/gh.tar.gz": ("GH_SHA256", [_asset("cli/cli", "v" + gh, "gh_%s_linux_amd64.tar.gz" % gh)]),
        "worker-tools/gh-stack": ("GH_STACK_SHA256", [_asset(stack, stack_tag, "linux-amd64")]),
        "worker-tools/bazelisk": ("BAZELISK_SHA256", [_asset("bazelbuild/bazelisk", "v" + args["BAZELISK_VERSION"], "bazelisk-linux-amd64")]),
        "worker-tools/bazel": ("BAZEL_SHA256", [_asset("bazelbuild/bazel", bazel, "bazel-%s-linux-x86_64" % bazel)]),
        "worker-toolchain/uv.tar.gz": ("UV_SHA256", [_asset("astral-sh/uv", uv, "uv-x86_64-unknown-linux-gnu.tar.gz")]),
        "worker-toolchain/node.tar.xz": ("NODE_SHA256", ["https://nodejs.org/dist/v%s/node-v%s-linux-x64.tar.xz" % (node, node)]),
        "worker-toolchain/awscli.zip": ("AWS_CLI_SHA256", ["https://awscli.amazonaws.com/awscli-exe-linux-x86_64-%s.zip" % aws]),
        "worker-toolchain/go.tar.gz": ("GO_SHA256", ["https://go.dev/dl/go%s.linux-amd64.tar.gz" % go]),
        "worker-toolchain/kubectl": ("KUBECTL_SHA256", ["https://dl.k8s.io/release/v%s/bin/linux/amd64/kubectl" % kubectl]),
        "worker-toolchain/yq": ("YQ_SHA256", [_asset("mikefarah/yq", "v" + yq, "yq_linux_amd64")]),
        "worker-toolchain/agent-browser.tgz": ("AGENT_BROWSER_PACKAGE_SHA256", ["https://registry.npmjs.org/agent-browser/-/agent-browser-%s.tgz" % agent_browser]),
        "worker-toolchain/gcloud.tar.gz": ("GCLOUD_SHA256", ["https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-%s-linux-x86_64.tar.gz" % gcloud]),
        "worker-toolchain/agent-browser": ("AGENT_BROWSER_SHA256", [_asset("vercel-labs/agent-browser", "v" + agent_browser, "agent-browser-linux-x64")]),
        "worker-tar/musl.tar.gz": ("MUSL_SHA256", ["https://musl.libc.org/releases/musl-%s.tar.gz" % musl, "https://distfiles.alpinelinux.org/distfiles/edge/musl-%s.tar.gz" % musl]),
        "worker-tar/" + orig: ("TAR_ORIG_SHA256", [base + "/" + orig for base in [launchpad, snapshot, archive]]),
        "worker-tar/" + debian: ("TAR_DEBIAN_SHA256", [base + "/" + debian for base in [launchpad, snapshot, archive]]),
    }
    codegraph = json.decode(rctx.read(rctx.attr.codegraph_manifest))["dependencies"]["@colbymchenry/codegraph"]
    platform = "arm64" if rctx.os.arch in ("aarch64", "arm64") else "x64"
    codegraph_root = rctx.path(rctx.attr.codegraph_manifest).dirname
    codegraph_node = codegraph_root.get_child("node_modules/@colbymchenry/codegraph-linux-" + platform + "/node")
    node_version = rctx.execute([codegraph_node, "--version"])
    if node_version.return_code != 0:
        fail("cannot read CodeGraph's bundled Node version: %s" % node_version.stderr)
    raw_sources = [
        ("oven-sh/bun", "bun-v" + args["BUN_VERSION"], "LICENSE.md"),
        (omp, omp_tag, "LICENSE"),
        (omp, omp_tag, "packages/coding-agent/THIRD-PARTY-NOTICES.txt"),
        (omp, omp_tag, "packages/natives/THIRD-PARTY-NOTICES.txt"),
        (jj, jj_tag, "LICENSE"),
        (jj, jj_tag, "Cargo.lock"),
        ("cli/cli", "v" + gh, "LICENSE"),
        (stack, stack_tag, "LICENSE"),
        (stack, stack_tag, "go.mod"),
        (watchman, watchman_tag, "LICENSE"),
        (watchman, watchman_tag, ".github/workflows/linux.yml"),
        ("jdx/mise", mise, "LICENSE"),
        ("jdx/mise", mise, "Cargo.lock"),
        ("astral-sh/uv", uv, "LICENSE-APACHE"),
        ("astral-sh/uv", uv, "LICENSE-MIT"),
        ("astral-sh/uv", uv, "Cargo.lock"),
        ("aws/aws-cli", aws, "LICENSE.txt"),
        ("kubernetes/kubernetes", "v" + kubectl, "LICENSE"),
        ("kubernetes/kubernetes", "v" + kubectl, "go.mod"),
        ("mikefarah/yq", "v" + yq, "LICENSE"),
        ("mikefarah/yq", "v" + yq, "go.mod"),
        ("colbymchenry/codegraph", "v" + codegraph, "LICENSE"),
        ("nodejs/node", node_version.stdout.strip(), "LICENSE"),
        ("golang/go", "go" + go, "LICENSE"),
        ("golang/tools", "gopls/v" + args["GOPLS_VERSION"], "LICENSE"),
        ("golang/tools", "gopls/v" + args["GOPLS_VERSION"], "gopls/go.mod"),
        ("vercel-labs/agent-browser", "v" + agent_browser, "cli/src/native/react/installHook.js"),
        ("vercel-labs/agent-browser", "v" + agent_browser, "cli/Cargo.lock"),
        ("vercel-labs/agent-browser", "v" + agent_browser, "pnpm-lock.yaml"),
        ("bazelbuild/bazelisk", "v" + args["BAZELISK_VERSION"], "LICENSE"),
        ("bazelbuild/bazelisk", "v" + args["BAZELISK_VERSION"], "go.mod"),
        ("bazelbuild/bazel", bazel, "LICENSE"),
        ("bazelbuild/bazel", bazel, "maven_install.json"),
        ("bazelbuild/bazel", bazel, "third_party/BUILD"),
    ]
    pending = []
    for file, (key, urls) in downloads.items():
        sha256 = args[key]
        if len(sha256) != 64 or any([char not in "0123456789abcdef" for char in sha256.elems()]):
            fail("worker.Dockerfile's ARG %s is not a SHA-256 digest" % key)
        pending.append(rctx.download(url = urls, output = file, sha256 = sha256, block = False))
    # These are notices and the source files the notices link to, not executable inputs. Their
    # downloaded bytes are declared runfiles, so a different copy cannot reuse a test result.
    outputs = sorted(downloads)
    for repo, ref, path in raw_sources:
        name = "%s/%s/%s" % (repo, ref, path)
        # Some source references are BUILD files; do not create Bazel subpackages.
        file = "worker-notices/" + name + ".source"
        pending.append(rctx.download(url = "https://raw.githubusercontent.com/" + name, output = file, block = False))
        outputs.append(file)
    npm_lock = json.decode(rctx.read(rctx.attr.npm_lock))
    for path, pkg in npm_lock["packages"].items():
        if not path:
            continue
        file = "worker-npm/%s/archive.tgz" % path
        pending.append(rctx.download(url = pkg["resolved"], output = file, integrity = pkg["integrity"], block = False))
        outputs.append(file)
    # PyPI's metadata supplies URLs, not trust: every wheel must match the checked-in lock.
    wheel_locks = {}
    requirement = ("", "")
    for line in rctx.read(rctx.attr.azure_lock).splitlines():
        line = line.strip()
        if line and not line.startswith("#") and not line.startswith("--"):
            name, sep, version = line.split(" ")[0].partition("==")
            if not sep or not name or not version:
                fail("not an exact Azure CLI requirement: %s" % line)
            requirement = (name, version)
            wheel_locks[requirement] = []
        elif line.startswith("--hash=sha256:"):
            wheel_locks[requirement].append(line[len("--hash=sha256:"):].split(" ")[0])
    metadata = {}
    for name, version in wheel_locks:
        file = ".pypi/%s.json" % name
        request = rctx.download(url = "https://pypi.org/pypi/%s/%s/json" % (name, version), output = file, block = False)
        metadata[(name, version)] = (file, request)
    for requirement, (file, request) in metadata.items():
        request.wait()
        matched = False
        for pkg in json.decode(rctx.read(file))["urls"]:
            sha256 = pkg["digests"]["sha256"]
            name = pkg["filename"]
            if pkg["packagetype"] != "bdist_wheel" or sha256 not in wheel_locks[requirement]:
                continue
            if not name.endswith("-any.whl") and ("linux" not in name or "x86_64" not in name):
                continue
            dest = "worker-python/wheels/" + name
            pending.append(rctx.download(url = pkg["url"], output = dest, sha256 = sha256, block = False))
            outputs.append(dest)
            matched = True
        if not matched:
            fail("Azure CLI lock has no Linux x86_64 or universal wheel for %s==%s" % requirement)
    rctx.delete(".pypi")
    python_archive = "worker-python/cpython.tar.gz"
    build = args["AZURE_CLI_PYTHON_BUILD"]
    version = args["AZURE_CLI_PYTHON_VERSION"]
    pending.append(rctx.download(
        url = "https://github.com/astral-sh/python-build-standalone/releases/download/%s/cpython-%s%%2B%s-x86_64-unknown-linux-gnu-install_only_stripped.tar.gz" % (build, version, build),
        output = python_archive,
        sha256 = args["AZURE_CLI_PYTHON_SHA256"],
        block = False,
    ))
    outputs.append(python_archive)
    webkit = args["WORKER_WEBKIT_REVISION"]
    webkit_archive = "worker-webkit/webkit-%s.zip" % webkit
    pending.append(rctx.download(
        url = "https://cdn.playwright.dev/dbazure/download/playwright/builds/webkit/%s/webkit-debian-13.zip" % webkit,
        output = webkit_archive,
        sha256 = args["WORKER_WEBKIT_SHA256"],
        block = False,
    ))
    outputs.append(webkit_archive)
    # Pack the exact default package managers from the pinned Node distribution. The Docker
    # probe uses Corepack's own archive importer and never runs its registry client.
    node_dir = "node-v%s-linux-%s" % (node, platform)
    if platform == "arm64":
        rctx.download(
            url = "https://nodejs.org/dist/v%s/%s.tar.xz" % (node, node_dir),
            output = ".node-arm64.tar.xz",
            sha256 = args["WORKER_NODE_ARM64_SHA256"],
        )
        node_archive = ".node-arm64.tar.xz"
    else:
        node_archive = "worker-toolchain/node.tar.xz"
    for fetch in pending:
        fetch.wait()
    rctx.extract(node_archive, output = ".node", stripPrefix = node_dir)
    corepack = rctx.read(".node/lib/node_modules/corepack/dist/lib/corepack.cjs")
    defaults = []
    for name in ["pnpm", "yarn"]:
        block = corepack.split("    %s: {\n" % name, 1)
        if len(block) != 2:
            fail("Node's Corepack config names no default for %s" % name)
        line = block[1].splitlines()[0].strip()
        if not line.startswith('default: \"') or not line.endswith('\",'):
            fail("cannot read the default version of %s in Node's Corepack config" % name)
        defaults.append(name + "@" + line[len('default: \"'):-2])
    pack = "worker-corepack/corepack.tgz"
    rctx.file("worker-corepack/.keep", "", executable = False)
    result = rctx.execute(
        [rctx.path(".node/bin/node"), rctx.path(".node/lib/node_modules/corepack/dist/corepack.js"), "pack", "--output", rctx.path(".corepack.tgz")] + defaults,
        environment = {"COREPACK_HOME": str(rctx.path(".corepack-home")), "COREPACK_DEFAULT_TO_LATEST": "0"},
        timeout = 300,
    )
    if result.return_code != 0:
        fail("cannot pack Node's default package managers: %s" % result.stderr)
    rctx.file(".corepack-stable/.keep", "", executable = False)
    result = rctx.execute(["tar", "-xzf", ".corepack.tgz", "-C", ".corepack-stable"])
    if result.return_code != 0:
        fail("cannot unpack the Corepack archive for normalization: %s" % result.stderr)
    rctx.delete(".corepack-stable/.keep")
    result = rctx.execute(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "-czf", pack, "-C", ".corepack-stable", "pnpm", "yarn"])
    if result.return_code != 0:
        fail("cannot normalize the Corepack archive: %s" % result.stderr)
    for scratch in [".node", ".node-arm64.tar.xz", ".corepack-home", ".corepack.tgz", ".corepack-stable"]:
        rctx.delete(scratch)
    outputs.append(pack)
    rctx.file("BUILD.bazel", """exports_files(%s, visibility = ["//visibility:public"])
filegroup(name = "assets", srcs = %s, visibility = ["//visibility:public"])
""" % (repr(outputs), repr(outputs)))

worker_image_assets = repository_rule(
    implementation = _worker_image_assets_impl,
    attrs = {
        "dockerfile": attr.label(mandatory = True, allow_single_file = True),
        "omp_pin": attr.label(mandatory = True, allow_single_file = True),
        "codegraph_manifest": attr.label(mandatory = True, allow_single_file = True),
        "npm_lock": attr.label(mandatory = True, allow_single_file = True),
        "azure_lock": attr.label(mandatory = True, allow_single_file = True),
    },
)
