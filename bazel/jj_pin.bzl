"""jj_pin: which jj rows of .github/ci-tools.yaml moved from the change base, and their archives.

The decision reads the head's and the base's manifests with ci_tools_row, the reader each fetch of
a row runs (bazel/ci_tools.bzl), and compares each jj row whole: a change to any field the row
holds, its signer_workflow and source_ref among them, moves the pin. The repository fetches a
row's primary archive, held to its primary_digest, only where the row moved, so an unchanged pin
reads nothing from the release's address. //:jj_pin_attestation reads decision.json and verifies
each archive it names.
"""

load(":ci_tools.bzl", "ci_tools_registry", "ci_tools_row")

_PINS = ("jj", "jj-aarch64")

_VERIFIERS = ("gh", "gh-aarch64", "jq", "jq-aarch64", "pyyaml")

_KINDS = ("pull-request", "merged-range")

def jj_pin_decision(head_text, base_text, base_kind):
    """Which jj rows moved from the base's manifest to the head's.

    Args:
      head_text: the head's .github/ci-tools.yaml.
      base_text: the base's.
      base_kind: LEGION_BASE_KIND as the base holds it, or None.

    Returns:
      A dict: pins, for each jj row its name, the head's and the base's rows (None where the
      manifest holds none) and whether it moved; tools, the verifier rows and registry that moved;
      fetch, the rows whose primary archive the check reads.
    """
    pins = []
    for name in _PINS:
        head = ci_tools_row(head_text, name)
        base = ci_tools_row(base_text, name)
        pins.append({"base": base, "head": head, "moved": head != base, "row": name})
    tools = [name for name in _VERIFIERS if ci_tools_row(head_text, name) != ci_tools_row(base_text, name)]
    if ci_tools_registry(head_text) != ci_tools_registry(base_text):
        tools.append("registry")
    fetch = [pin["row"] for pin in pins if pin["moved"] and pin["head"] != None]
    if base_kind not in _KINDS or (base_kind == "pull-request" and tools):
        fetch = []
    return {"fetch": fetch, "pins": pins, "tools": tools}

def _archive(rctx, row, fields):
    primary = fields.get("primary", "")
    digest = fields.get("primary_digest", "")
    asset = primary.rpartition("/")[2]
    if not primary.startswith("https://") or asset in ("", ".", "..") or not digest:
        fail("jj_pin: the row %s of .github/ci-tools.yaml moved, and it names no primary at an https address with a primary_digest, the archive //:jj_pin_attestation verifies" % row)
    archive = "%s/%s" % (row, asset)
    rctx.download(url = primary, output = archive, sha256 = digest)
    return archive

def _jj_pin_impl(rctx):
    state_file = rctx.path(rctx.attr.base)
    base = state_file.dirname
    decision = {"state": rctx.read(state_file).strip()}
    if decision["state"] == "base":
        kind_file = base.get_child("base_kind")
        manifest = base.get_child("files/.github/ci-tools.yaml")
        rctx.watch(kind_file)
        rctx.watch(manifest)
        if manifest.exists:
            kind = rctx.read(kind_file).strip() if kind_file.exists else None
            decision.update(jj_pin_decision(rctx.read(rctx.attr.ci_tools), rctx.read(manifest), kind))
    archives = []
    for pin in decision.get("pins", []):
        if pin["row"] in decision["fetch"]:
            pin["archive"] = _archive(rctx, pin["row"], pin["head"])
            archives.append(pin["archive"])
    rctx.file("decision.json", json.encode(decision) + "\n", executable = False, legacy_utf8 = False)
    rctx.file("BUILD.bazel", 'exports_files(["decision.json"], visibility = ["//visibility:public"])\n\nfilegroup(name = "archives", srcs = %r, visibility = ["//visibility:public"])\n' % archives, executable = False)

jj_pin = repository_rule(
    implementation = _jj_pin_impl,
    attrs = {
        "base": attr.label(mandatory = True, doc = "The state file of the change_base repository that stages the base's .github/ci-tools.yaml with base_kind = True: @jj_pin_base//:state."),
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The head's tool manifest: //:.github/ci-tools.yaml."),
    },
    doc = "Whether each jj row moved from the change base, as decision.json, and each moved row's primary archive, as :archives.",
)
