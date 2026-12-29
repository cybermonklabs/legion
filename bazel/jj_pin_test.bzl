"""Tests of jj_pin_decision: which jj rows moved from the base, read with ci_tools_row, and which archives Bazel fetches."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load(":jj_pin.bzl", "jj_pin_decision")

_TOOLS = """
  - name: gh
    version: 2.98.0
    digest: 1111111111111111111111111111111111111111111111111111111111111111

  - name: pyyaml
    version: 6.0.2
    digest: 2222222222222222222222222222222222222222222222222222222222222222
"""

def _row(name, arch, signer = ".github/workflows/sami-build.yml", ref = "refs/heads/sami", extra = ""):
    url = "https://github.com/sjawhar/jj/releases/download/v0.48.0/jj-v0.48.0-%s-unknown-linux-musl.tar.gz" % arch
    lines = [
        "  - name: " + name,
        "    version: 0.48.0",
        "    digest: 02edb411" + "0" * 56,
        "    primary_source: github-release",
        "    primary: " + url,
        "    primary_digest: e7d9bfb6" + "0" * 56,
        "    primary_member: ./jj",
        "    second_source: ghcr-mirror",
        "    mirror_from: " + url,
        "    mirror_member: ./jj",
    ]
    if signer != None:
        lines.append("    signer_workflow: " + signer)
    if ref != None:
        lines.append("    source_ref: " + ref)
    return "\n".join(lines) + "\n" + extra + "\n"

def _manifest(jj = {}, arm = {}, tools = _TOOLS, registry = "ghcr.io/example/ci"):
    return "registry: %s\n\ntools:\n%s%s%s" % (registry, _row("jj", "x86_64", **jj), _row("jj-aarch64", "aarch64", **arm), tools)

def _moved(decision):
    return [pin["row"] for pin in decision["pins"] if pin["moved"]]

def _jj_pin_decision_test_impl(ctx):
    env = unittest.begin(ctx)
    base = _manifest()
    for what, head, moved in [
        ("identical rows", _manifest(), []),
        ("rows whose comment lines alone differ", _manifest(jj = {"extra": "    # a note\n"}), []),
        ("a jj row whose signer_workflow alone moved", _manifest(jj = {"signer": ".github/workflows/other.yml"}), ["jj"]),
        ("a jj-aarch64 row whose source_ref alone moved", _manifest(arm = {"ref": "refs/heads/other"}), ["jj-aarch64"]),
        ("a row with a field no fetch reads", _manifest(jj = {"extra": "    note: x\n"}), ["jj"]),
        ("rows that lose the signer_workflow and source_ref the base's hold", _manifest(jj = {"signer": None, "ref": None}, arm = {"signer": None, "ref": None}), ["jj", "jj-aarch64"]),
        ("a line indented past four spaces, which ci_tools_row passes over", _manifest(jj = {"extra": "      digest: 1\n"}), []),
    ]:
        decision = jj_pin_decision(head, base, "pull-request")
        asserts.equals(env, moved, _moved(decision), "the rows that moved in " + what)
        asserts.equals(env, moved, decision["fetch"], "the archives Bazel fetches for " + what)
        asserts.equals(env, [], decision["tools"], "the verifier rows that moved in " + what)

    gained = jj_pin_decision(_manifest(), _manifest(jj = {"signer": None, "ref": None}, arm = {"signer": None, "ref": None}), "pull-request")
    asserts.equals(env, ["jj", "jj-aarch64"], gained["fetch"], "the archives Bazel fetches where the head's rows gain the signer_workflow and source_ref the base's lack")

    pins = jj_pin_decision(_manifest(jj = {"signer": ".github/workflows/other.yml"}), base, "pull-request")["pins"]
    asserts.equals(env, ".github/workflows/other.yml", pins[0]["head"]["signer_workflow"], "the head's row, as ci_tools_row reads it")
    asserts.equals(env, ".github/workflows/sami-build.yml", pins[0]["base"]["signer_workflow"], "the base's row, as ci_tools_row reads it")

    absent = jj_pin_decision(_manifest(), "registry: ghcr.io/example/ci\n\ntools:\n" + _TOOLS, "pull-request")
    asserts.equals(env, ["jj", "jj-aarch64"], absent["fetch"], "a base with no jj rows")
    asserts.equals(env, None, absent["pins"][0]["base"], "the base's row where the base holds none")

    no_head = jj_pin_decision("registry: ghcr.io/example/ci\n\ntools:\n" + _TOOLS, base, "pull-request")
    asserts.equals(env, ["jj", "jj-aarch64"], _moved(no_head), "a head with no jj rows")
    asserts.equals(env, [], no_head["fetch"], "a head with no jj row fetches nothing")

    moved_tools = _manifest(jj = {"signer": ".github/workflows/other.yml"}, tools = _TOOLS.replace("2.98.0", "2.99.0"), registry = "ghcr.io/example/other")
    pull = jj_pin_decision(moved_tools, base, "pull-request")
    asserts.equals(env, ["gh", "registry"], pull["tools"], "the verifier rows and registry that moved")
    asserts.equals(env, [], pull["fetch"], "a pull request that moves the pin and a verifier row fetches nothing")
    asserts.equals(env, ["jj"], jj_pin_decision(moved_tools, base, "merged-range")["fetch"], "a merged range that moves the pin and a verifier row")
    asserts.equals(env, [], jj_pin_decision(_manifest(jj = {"signer": ".github/workflows/other.yml"}), base, "push")["fetch"], "a base_kind the check refuses fetches nothing")
    asserts.equals(env, [], jj_pin_decision(_manifest(jj = {"signer": ".github/workflows/other.yml"}), base, None)["fetch"], "no base_kind fetches nothing")
    return unittest.end(env)

jj_pin_decision_test = unittest.make(_jj_pin_decision_test_impl)
