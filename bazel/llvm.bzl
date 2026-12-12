"""The C and C++ toolchain of every Bazel build: the LLVM image .github/llvm/llvm.Dockerfile builds,
at the digest its `built:` row of .github/ci-images.yaml pins.

The image adds /opt/llvm, in its last layer, to the Debian copy its stages build on: clang, lld,
llvm-ar and clang's resource headers, a few hundred megabytes of the multi-gigabyte LLVM release
archive. This rule reads that layer alone. The Docker build of packages/envoy/docker/Dockerfile
copies the same directory out of the same digest, and CI's host go
builds take it through .github/actions/install-llvm, so every cgo build of the repository compiles
with one clang. The C library, its headers and the GCC runtime (crt files, libgcc) are the host's:
glibc and libgcc are what every Linux machine this repository builds on already has.
v8go brings the C++ library its code is compiled against (packages/envoy's mdengine), so this
toolchain links no C++ standard library of its own.
"""

load("//bazel:ci_tools.bzl", "ci_tools_registry", "ghcr_pull_token")

# The directory of the repository the manifests go to, deleted once the layer is extracted.
_DOWNLOADS = "_llvm_downloads"

# The registry's media types for an image index and an image manifest, OCI's and Docker's.
_ACCEPT = ", ".join([
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
])

_INDEX_TYPES = [
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
]

_LAYER_TYPES = [
    "application/vnd.oci.image.layer.v1.tar+gzip",
    "application/vnd.docker.image.rootfs.diff.tar.gzip",
]

# Each machine the image is built for: its platform in the image index, Bazel's name for its CPU,
# its constraint and clang's target triple.
_MACHINES = {
    "aarch64": struct(architecture = "arm64", cpu = "aarch64", constraint = "@platforms//cpu:aarch64", triple = "aarch64-unknown-linux-gnu"),
    "amd64": struct(architecture = "amd64", cpu = "k8", constraint = "@platforms//cpu:x86_64", triple = "x86_64-unknown-linux-gnu"),
    "arm64": struct(architecture = "arm64", cpu = "aarch64", constraint = "@platforms//cpu:aarch64", triple = "aarch64-unknown-linux-gnu"),
    "x86_64": struct(architecture = "amd64", cpu = "k8", constraint = "@platforms//cpu:x86_64", triple = "x86_64-unknown-linux-gnu"),
}

def ci_images_built_row(text, dockerfile):
    """The fields of the row of .github/ci-images.yaml built from `dockerfile`, as strings, or None.

    The rows are flat `key: value` lines under `  - built: <dockerfile>` or `  - upstream: <ref>`,
    which a line reader reads; Starlark has no YAML reader.
    """
    fields = None
    for line in text.splitlines():
        if line.startswith("  - "):
            if fields != None:
                break
            key, _, value = line[len("  - "):].partition(":")
            if key.strip() == "built" and value.strip() == dockerfile:
                fields = {"built": dockerfile}
            continue
        if fields == None:
            continue
        if line and not line.startswith(" "):
            break
        stripped = line.strip()
        if not line.startswith("    ") or stripped.startswith("#") or ":" not in stripped:
            continue
        key, _, value = stripped.partition(":")
        fields[key.strip()] = value.strip().strip("\"")
    return fields

def _hex(digest, what):
    if not digest.startswith("sha256:") or len(digest) != len("sha256:") + 64:
        fail("llvm_toolchain: %s is %r, not a sha256: digest" % (what, digest))
    return digest[len("sha256:"):]

def _registry_fetch(rctx, state, url, output, digest, what):
    """Downloads `url` into `output`, held to `digest`. The repository cache answers first, so a
    machine whose cache holds the bytes reads no registry; the pull token is asked for once."""
    sha256 = _hex(digest, what)
    if rctx.download(url = "file:///nonexistent/%s" % sha256, output = output, sha256 = sha256, allow_fail = True).success:
        return
    if state.get("token") == None:
        token = ghcr_pull_token(rctx, state["token_url"], _DOWNLOADS)
        if token == None:
            fail("llvm_toolchain: the registry's pull token request %s answered no token, so %s cannot be read" % (state["token_url"], what))
        state["token"] = token
    rctx.download(
        url = url,
        output = output,
        sha256 = sha256,
        auth = {url: {"type": "pattern", "pattern": "Bearer <password>", "password": state["token"]}},
        headers = {"Accept": _ACCEPT},
    )

def _llvm_toolchain_impl(rctx):
    text = rctx.read(rctx.attr.ci_images)
    row = ci_images_built_row(text, rctx.attr.dockerfile)
    if row == None or not row.get("digest"):
        fail("llvm_toolchain: .github/ci-images.yaml has no `built: %s` row with a digest; the image's first push publishes it and prints the digest to write there" % rctx.attr.dockerfile)
    registry = ci_tools_registry(text)
    if not registry or "/" not in registry:
        fail("llvm_toolchain: .github/ci-images.yaml names no registry: package <host>/<path>")
    host, _, path = registry.partition("/")
    machine = _MACHINES.get(rctx.os.arch)
    if rctx.os.name != "linux" or machine == None:
        fail("llvm_toolchain: the LLVM image is built for linux on amd64 and arm64, and this machine is %s on %s" % (rctx.os.name, rctx.os.arch))
    state = {"token_url": "https://%s/token?service=%s&scope=repository:%s:pull" % (host, host, path)}
    manifests = "https://%s/v2/%s/manifests/" % (host, path)

    # The row pins an index of one image per platform; /opt/llvm is the last layer of each, which
    # .github/llvm/llvm.Dockerfile's final COPY adds on the Debian copy its stages build on.
    _registry_fetch(rctx, state, manifests + row["digest"], "%s/index.json" % _DOWNLOADS, row["digest"], "the row's image")
    index = json.decode(rctx.read("%s/index.json" % _DOWNLOADS))
    digest = row["digest"]
    if index.get("mediaType") in _INDEX_TYPES:
        chosen = [
            m
            for m in index.get("manifests", [])
            if m.get("platform", {}).get("os") == "linux" and m.get("platform", {}).get("architecture") == machine.architecture
        ]
        if len(chosen) != 1:
            fail("llvm_toolchain: the index %s@%s holds %d images for linux/%s, not one" % (registry, row["digest"], len(chosen), machine.architecture))
        digest = chosen[0]["digest"]
        _registry_fetch(rctx, state, manifests + digest, "%s/manifest.json" % _DOWNLOADS, digest, "the linux/%s image" % machine.architecture)
        manifest = json.decode(rctx.read("%s/manifest.json" % _DOWNLOADS))
    else:
        manifest = index
    layers = manifest.get("layers", [])
    if not layers or layers[-1].get("mediaType") not in _LAYER_TYPES:
        fail("llvm_toolchain: the image %s@%s must end in a gzip layer, /opt/llvm, as .github/llvm/llvm.Dockerfile builds it; its layers are %s" % (registry, digest, [layer.get("mediaType") for layer in layers]))
    layer = layers[-1]["digest"]
    archive = "%s/layer.tar.gz" % _DOWNLOADS
    _registry_fetch(rctx, state, "https://%s/v2/%s/blobs/%s" % (host, path, layer), archive, layer, "the image's layer")
    rctx.extract(archive = archive, strip_prefix = "opt/llvm")
    rctx.delete(_DOWNLOADS)

    versions = [entry.basename for entry in rctx.path("lib/clang").readdir()]
    if len(versions) != 1:
        fail("llvm_toolchain: the image's lib/clang holds %s, not one clang resource directory" % versions)
    rctx.template("BUILD.bazel", rctx.attr._build_template, {
        "{clang_major}": versions[0],
        "{cpu}": machine.cpu,
        "{cpu_constraint}": machine.constraint,
        "{repository}": rctx.name,
        "{triple}": machine.triple,
    })

llvm_toolchain = repository_rule(
    implementation = _llvm_toolchain_impl,
    attrs = {
        "ci_images": attr.label(allow_single_file = True, mandatory = True, doc = "The image manifest whose `built:` row pins the toolchain image: //:.github/ci-images.yaml."),
        "dockerfile": attr.string(mandatory = True, doc = "The Dockerfile that row is built from: .github/llvm/llvm.Dockerfile."),
        "_build_template": attr.label(default = "//bazel:llvm.BUILD.tpl", allow_single_file = True),
    },
    doc = "The LLVM toolchain image's /opt/llvm for this machine, from the digest .github/ci-images.yaml pins, with a cc_toolchain over it.",
)
