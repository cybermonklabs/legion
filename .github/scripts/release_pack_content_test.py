import atexit
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent
CHECKOUT = SCRIPTS.parent.parent


def _file_hash(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


# (family, package_dir relative to repo root, npm name, pre_build script or None)
FAMILIES = [
    ("pi_envoy", "packages/pi-envoy", "@sjawhar/pi-envoy",
     ".github/scripts/release-pack-prebuild-pi-envoy.sh"),
    ("pi_legion", "packages/pi-legion", "@sjawhar/pi-legion",
     ".github/scripts/release-pack-prebuild-pi-legion.sh"),
    ("pi_dispatch", "plugins/pi-dispatch", "@sjawhar/pi-dispatch",
     ".github/scripts/release-pack-prebuild-pi-dispatch.sh"),
    ("claude_envoy", "packages/claude-envoy", "@sjawhar/claude-envoy",
     ".github/scripts/release-pack-prebuild-claude.sh"),
    ("codex_envoy", "packages/claude-envoy/codex", "@sjawhar/codex-envoy",
     ".github/scripts/release-pack-prebuild-codex.sh"),
    ("pi_cipher", "plugins/pi-cipher", "@sjawhar/pi-cipher", None),
    ("claude_code_cipher", "plugins/claude-code-cipher", "@sjawhar/claude-code-cipher", None),
    ("codex_cipher", "plugins/codex-cipher", "@sjawhar/codex-cipher", None),
]

# Member contracts for identity tests.  Each family maps to a frozenset of
# allowed tarball member patterns.  An entry ending in ``/`` is a directory
# prefix: any member whose path starts with it passes.  Every other entry
# is an exact path.  The identity test verifies every tarball member
# matches at least one entry.  This contract is a literal independent of
# the production prebuild and prepack hooks, so a hook change that adds
# an unexpected file fails the test even when both sides run the same hook.
#
# Update a contract only after reviewing the production change that adds
# or removes a shipped path.
#
# Common structure under ``package/`` (bun pm pack prefix):
#   package.json              — always present
#   README.md                 — from files list or npm default
#   dist/skills/<name>/       — skills staged by pi-plugin-prepack.sh
#   dist/<entry>.js           — extension entry built by prebuild/prepack
#   dist/dispatch.js          — dispatch CLI (pi-envoy, pi-dispatch)
#   dist/THIRD_PARTY_NOTICES  — generated notice file
#   bin/                      — CLI wrappers
_MEMBER_CONTRACTS = {
    "pi_envoy": frozenset({
        "package/package.json",
        "package/README.md",
        "package/dist/envoy.js",
        "package/dist/dispatch.js",
        "package/dist/THIRD_PARTY_NOTICES",
        "package/dist/skills/",         # prefix
        "package/bin/",                 # prefix
    }),
    "pi_legion": frozenset({
        "package/package.json",
        "package/dist/legion.js",
        "package/dist/THIRD_PARTY_NOTICES",
        "package/dist/skills/",         # prefix
        "package/agents/",              # prefix
        "package/preload/",             # prefix
    }),
    "pi_dispatch": frozenset({
        "package/package.json",
        "package/dist/extension.js",
        "package/dist/dispatch.js",
        "package/dist/THIRD_PARTY_NOTICES",
        "package/dist/skills/",         # prefix
        "package/bin/",                 # prefix
    }),
    "pi_cipher": frozenset({
        "package/package.json",
        "package/README.md",
        "package/dist/skills/",         # prefix
    }),
    "claude_code_cipher": frozenset({
        "package/package.json",
        "package/README.md",
        "package/.claude-plugin/",      # prefix
        "package/skills/",              # prefix
    }),
    "codex_cipher": frozenset({
        "package/package.json",
        "package/README.md",
        "package/.codex-plugin/",       # prefix
        "package/skills/",              # prefix
    }),
    "claude_envoy": frozenset({
        "package/package.json",
        "package/README.md",
        "package/AGENTS.md",
        "package/ARCHITECTURE.md",
        "package/.mcp.json",
        "package/.claude-plugin/",      # prefix
        "package/.omp-plugin/",         # prefix
        "package/bin/",                 # prefix
        "package/dist/",               # prefix
        "package/hooks/",              # prefix
        "package/legion/",             # prefix
        "package/scripts/",            # prefix
        "package/skills/",             # prefix
        "package/src/",                # prefix
    }),
    "codex_envoy": frozenset({
        "package/package.json",
        "package/README.md",
        "package/.codex-plugin/",       # prefix
        "package/bin/",                 # prefix
        "package/dist/",               # prefix
        "package/hooks/",              # prefix
        "package/skills/",             # prefix
    }),
}

# Five mutations and the families whose pack changes for each.
MUTATIONS = [
    {
        "label": "dispatch-http.ts (DispatchClient via DISPATCH_URL_SETTING constant)",
        "file": "packages/envoy-client/src/dispatch-http.ts",
        "sed": r's/const DISPATCH_URL_SETTING = "the configured Dispatch URL"/const DISPATCH_URL_SETTING = "the configured Dispatch URL endpoint"/',
        "expected_changed": {"pi_envoy", "pi_legion", "pi_dispatch", "claude_envoy", "codex_envoy"},
    },
    {
        "label": "card-age.ts (shipped module in pi-envoy/src)",
        "file": "packages/pi-envoy/src/card-age.ts",
        "sed": r's/export const CARD_DELIVERED_ENTRY = "envoy-card-delivered"/export const CARD_DELIVERED_ENTRY = "envoy-card-delivered-MUTATED"/',
        "expected_changed": {"pi_envoy"},
    },
    {
        "label": "legion-phase-ops.ts (Legion module in pi-shared/src)",
        "file": "packages/pi-shared/src/legion-phase-ops.ts",
        "sed": r"s/return grantId;/return String(grantId);/",
        "expected_changed": {"pi_legion", "claude_envoy", "codex_envoy"},
    },
    {
        "label": "legion-phase-ops.test.ts (test file beside module)",
        "file": "packages/pi-shared/src/legion-phase-ops.test.ts",
        "sed": r"$ a\// test-only mutation marker",
        "expected_changed": set(),
    },
    {
        "label": "agent-secrets SKILL.md (shipped skill in all cipher and envoy families)",
        "file": "skills/agent-secrets/SKILL.md",
        "sed": r"$ a\<!-- cipher mutation marker -->",
        "expected_changed": {"pi_envoy", "claude_envoy", "codex_envoy", "pi_cipher", "claude_code_cipher", "codex_cipher"},
    },
]

_STAGE_DIRS = [
    ".github",
    "packages/cipher-client",
    "packages/claude-envoy",
    "packages/contracts",
    "packages/envoy-client",
    "packages/pi-envoy",
    "packages/pi-legion",
    "packages/pi-shared",
    "patches",
    "plugins/claude-code-cipher",
    "plugins/codex-cipher",
    "plugins/pi-cipher",
    "plugins/pi-dispatch",
    "scripts",
    "skills",
]

# Only these root-level files are copied into the staging tree.
_ROOT_ALLOW = frozenset({"package.json", "bun.lock", ".bun-version"})

# ---- Module-level target-private staging ----
# Built once per module load, reused by every test class in the same process.
# Each Bazel test target is a separate Python process and builds its own
# staging inside TEST_TMPDIR.  When multiple test classes run in one process
# (e.g. via ``python3 -m unittest``), _ensure_stage builds additional
# baselines incrementally without rebuilding the working copy.

_stage = {"tmpdir": None, "work": None, "baselines": {}}

# Four disjoint groups whose union is every family.  Each mutation and
# identity test is split into A/B/C/D targets so that every family is
# checked for every mutation while each target packs at most two
# baselines and runs at most two decisions -- well under 60 s.
_ALL_FAMILY_NAMES = frozenset(f[0] for f in FAMILIES)
_GROUPS = {
    "A": frozenset({"pi_envoy", "pi_cipher"}),
    "B": frozenset({"pi_dispatch", "claude_code_cipher"}),
    "C": frozenset({"claude_envoy", "codex_cipher"}),
    "D": frozenset({"pi_legion", "codex_envoy"}),
}
assert frozenset().union(*_GROUPS.values()) == _ALL_FAMILY_NAMES, (
    f"groups do not cover all families: "
    f"missing {_ALL_FAMILY_NAMES - frozenset().union(*_GROUPS.values())}")
for _ga, _fa in _GROUPS.items():
    for _gb, _fb in _GROUPS.items():
        if _ga < _gb:
            assert _fa & _fb == set(), f"groups {_ga} and {_gb} overlap: {_fa & _fb}"


def _stage_working_copy(tmpdir_path):
    """Create a private working copy of the checkout."""
    work = Path(tmpdir_path) / "work"
    work.mkdir()

    package_tops = {str(CHECKOUT / d) for d in _STAGE_DIRS
                    if d.startswith("packages/") or d.startswith("plugins/")}

    def _copy_ignore(directory, contents):
        ignored = set()
        if "node_modules" in contents:
            ignored.add("node_modules")
        if str(directory) in package_tops:
            for name in ("dist", "legion"):
                if name in contents:
                    ignored.add(name)
        return ignored

    for name in _ROOT_ALLOW:
        src = CHECKOUT / name
        if src.is_file():
            shutil.copy2(src, work / name)

    for d in _STAGE_DIRS:
        shutil.copytree(
            CHECKOUT / d, work / d,
            symlinks=True, ignore=_copy_ignore,
        )

    pkg_data = json.loads((work / "package.json").read_text())
    for ws in pkg_data.get("workspaces", []):
        ws_dir = work / ws
        if not ws_dir.exists():
            orig_dir = CHECKOUT / ws
            orig_manifest = orig_dir / "package.json"
            assert orig_manifest.exists(), (
                f"workspace {ws} has no package.json in {orig_dir}")
            ws_dir.mkdir(parents=True, exist_ok=True)
            shutil.copy2(orig_manifest, ws_dir / "package.json")
            ws_data = json.loads(orig_manifest.read_text())
            for dep_spec in {**ws_data.get("dependencies", {}),
                             **ws_data.get("devDependencies", {})}.values():
                if dep_spec.startswith("file:"):
                    dep_rel = dep_spec[len("file:"):]
                    # Resolve the target within the workspace stub
                    # directory; refuse paths that escape it.
                    dep_target = (ws_dir / dep_rel).resolve()
                    ws_resolved = ws_dir.resolve()
                    assert dep_target.is_relative_to(ws_resolved), (
                        f"file: dependency {dep_spec} in {ws} escapes "
                        f"workspace directory {ws_dir}")
                    # Copy from the declared Bazel input (checkout).
                    dep_src = CHECKOUT / ws / dep_rel
                    assert dep_src.is_file(), (
                        f"file: dependency {dep_spec} in {ws} not found "
                        f"at {dep_src} (is it in the Bazel data deps?)")
                    dep_target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(dep_src, dep_target)

    return work


def _pack_family(work, tmpdir_path, pkg_dir, pre_build, dest):
    """Pack a package using the same steps as release-pack-decision.sh.

    Creates an isolated copy of the staged tree (matching the decision
    script's tar pipe), runs ``bun install --frozen-lockfile`` inside
    it so workspace symlinks resolve within the copy, stamps version
    and repository.url, runs the production prebuild, and packs with
    bun pm pack.  The staged work tree is not modified.
    """
    version = "0.0.1"
    rel_pkg = str(pkg_dir.relative_to(work))
    isolated = Path(tmpdir_path) / f"isolated-{pkg_dir.name}"
    if isolated.exists():
        shutil.rmtree(isolated)
    isolated.mkdir()
    staging = Path(tmpdir_path) / f"staging-{pkg_dir.name}"
    staging.mkdir(exist_ok=True)

    # Create isolated copy via tar with pipefail.
    subprocess.run(
        ["bash", "-o", "pipefail", "-c",
         "tar -cf - --hard-dereference"
         " --exclude=.git --exclude=node_modules"
         ' -C "$1" . | tar -xf - -C "$2"',
         "_", str(work), str(isolated)],
        check=True, capture_output=True)

    # Install from the lockfile so workspace symlinks point inside the
    # isolated tree (release-pack-decision.sh:127-131).
    subprocess.run(
        ["bun", "install", "--frozen-lockfile", "--ignore-scripts"],
        check=True, capture_output=True, cwd=str(isolated), timeout=180)

    iso_pkg = isolated / rel_pkg
    manifest = iso_pkg / "package.json"

    # Stamp version and repository.url, matching decision script lines 139-142.
    url_result = subprocess.run(
        ["bash", str(isolated / ".github/scripts/repo-paths.sh"),
         "repository_url"],
        capture_output=True, text=True, cwd=str(isolated), check=True)
    url = url_result.stdout.strip()
    stamp_result = subprocess.run(
        ["jq", "--arg", "v", version, "--arg", "u", url,
         ".version = $v | .repository.url = $u"],
        input=manifest.read_text(), capture_output=True, text=True, check=True)
    manifest.write_text(stamp_result.stdout)

    # Stamp host descriptors, matching decision script lines 146-151.
    for hd in (".codex-plugin", ".claude-plugin", ".omp-plugin"):
        host_file = iso_pkg / hd / "plugin.json"
        if host_file.is_file():
            host_stamp = subprocess.run(
                ["jq", "--arg", "v", version, ".version = $v"],
                input=host_file.read_text(),
                capture_output=True, text=True, check=True)
            host_file.write_text(host_stamp.stdout)

    pack_from = iso_pkg
    if pre_build:
        result = subprocess.run(
            ["bash", str(isolated / pre_build), str(isolated),
             rel_pkg, str(staging), version],
            capture_output=True, text=True, cwd=str(isolated), timeout=180)
        if result.returncode != 0:
            raise RuntimeError(f"pre-build failed for {rel_pkg}: {result.stderr}")
        if (staging / "pack-from").is_dir():
            pack_from = staging / "pack-from"

    result = subprocess.run(
        ["bun", "pm", "pack", "--destination", str(dest)],
        capture_output=True, text=True, cwd=str(pack_from), timeout=120)
    if result.returncode != 0:
        raise RuntimeError(f"bun pm pack failed in {pack_from}: {result.stderr}")


def _ensure_stage(stage_families=None):
    """Build target-private staging inside TEST_TMPDIR.

    On the first call, creates the working copy and builds baselines for
    the requested families.  On subsequent calls (when multiple test
    classes share one Python process), builds any additional families
    that were not yet staged.

    Args:
        stage_families: set of family names to build baselines for.
            None means all families.  An empty set builds the working
            copy only (no baselines).
    """
    if _stage["tmpdir"] is None:
        _stage["tmpdir"] = tempfile.TemporaryDirectory()
        atexit.register(_stage["tmpdir"].cleanup)
        tmpdir_path = _stage["tmpdir"].name
        work = _stage_working_copy(tmpdir_path)
        _stage["work"] = work
        (Path(tmpdir_path) / "baselines").mkdir()
    work = _stage["work"]
    tmpdir_path = str(Path(work).parent)
    if stage_families is None:
        needed = FAMILIES
    else:
        needed = [f for f in FAMILIES if f[0] in stage_families]
    baselines = _stage["baselines"]
    base = Path(tmpdir_path) / "baselines"
    for family, pkg_dir, npm_name, pre_build in needed:
        if family in baselines:
            continue
        dest = base / family
        dest.mkdir(exist_ok=True)
        full_pkg = work / pkg_dir
        _pack_family(work, tmpdir_path, full_pkg, pre_build, dest)
        tarballs = list(dest.glob("*.tgz"))
        assert tarballs, f"no tarball for {family}"
        baselines[family] = tarballs[0]


def _run_decision(test_case, work, baseline_tgz, pkg_dir, npm_name, pre_build):
    """Run release-pack-decision.sh --previous-tarball and return its output.

    Uses the staged copy's script so BASH_SOURCE-derived root points at
    the staged work tree, not the original checkout.  pkg_dir must be
    relative (e.g. "packages/pi-envoy").
    """
    script = str(work / ".github/scripts/release-pack-decision.sh")
    cmd = ["bash", script]
    if pre_build:
        cmd.extend(["--pre-build", pre_build])
    cmd.extend(["--previous-tarball", str(baseline_tgz), pkg_dir, npm_name])
    result = subprocess.run(
        cmd, capture_output=True, text=True, cwd=str(work), timeout=180)
    test_case.assertEqual(result.returncode, 0,
                          f"decision script failed: {result.stderr}")
    return result.stdout.strip().split("\n")[-1]


def _tarball_members(tgz_path):
    """Return the set of member paths in a .tgz archive."""
    result = subprocess.run(
        ["tar", "-tzf", str(tgz_path)],
        capture_output=True, text=True, check=True)
    return frozenset(line for line in result.stdout.strip().split("\n") if line)



def _check_member_contract(test_case, family, tgz_path, contract):
    """Verify every tarball member matches the contract.

    ``contract`` is a frozenset of patterns.  An entry ending in ``/``
    is a directory prefix: a member passes if it starts with the prefix.
    Every other entry is an exact match.  Members that are bare directory
    entries (ending in ``/``) whose path equals a prefix entry also pass.

    Raises AssertionError for any member outside the contract (unexpected
    file added by a prepack change) or any non-prefix contract entry that
    has zero matches (expected file missing from the tarball).
    """
    members = _tarball_members(tgz_path)
    prefixes = frozenset(p for p in contract if p.endswith("/"))
    exact = contract - prefixes

    unexpected = set()
    for m in members:
        if m in exact:
            continue
        if any(m.startswith(p) or m == p for p in prefixes):
            continue
        unexpected.add(m)
    test_case.assertEqual(
        unexpected, set(),
        f"{family}: tarball contains members outside the contract: "
        f"{sorted(unexpected)}")

    # Verify every exact entry is present (catches missing expected files).
    missing_exact = exact - members
    test_case.assertEqual(
        missing_exact, set(),
        f"{family}: contract expects these exact members but they are "
        f"absent from the tarball: {sorted(missing_exact)}")

# ---- Test classes ----
# Each Bazel target runs one class in its own process.  Mutation and
# identity tests are split into A/B/C/D groups of two families so that
# every family is checked for every mutation while each target packs at
# most two baselines and runs at most two decisions.


def _preflight_baselines(test_case, stage_families):
    """Check that STAGE_FAMILIES matches FAMILIES and every baseline exists.

    Returns the staged family list.  Raises AssertionError before any
    decision or mutation if a baseline is missing.
    """
    baselines = _stage["baselines"]
    staged = [f for f in FAMILIES if f[0] in stage_families]
    test_case.assertEqual(
        len(staged), len(stage_families),
        f"STAGE_FAMILIES {sorted(stage_families)} does not match FAMILIES")
    for family, _, _, _ in staged:
        test_case.assertIn(
            family, baselines,
            f"no baseline for {family}; _ensure_stage did not build it")
    return staged


class _IdentityTestBase:
    """Base for identity tests.  Subclass sets STAGE_FAMILIES.

    Baselines and candidates are both packed with the PRODUCTION prebuild
    and prepack hooks.  The comparison must return "unchanged" (determinism).
    Independently, every tarball member is verified against the member
    contract (_MEMBER_CONTRACTS): a frozen set of allowed path patterns
    recorded as a literal in this file, NOT derived from the production
    hooks.  A prepack change that adds an unexpected file fails the
    contract check even though both packs include it identically.
    """
    STAGE_FAMILIES = None

    @classmethod
    def setUpClass(cls):
        _ensure_stage(stage_families=cls.STAGE_FAMILIES)

    def test_identity_unchanged(self):
        """Packing the same content twice gives 'unchanged' for staged families."""
        staged = _preflight_baselines(self, self.STAGE_FAMILIES)
        work = _stage["work"]
        baselines = _stage["baselines"]
        for family, pkg_dir, npm_name, pre_build in staged:
            with self.subTest(family=family):
                decision = _run_decision(
                    self, work, baselines[family],
                    pkg_dir, npm_name, pre_build)
                self.assertEqual(decision, "unchanged",
                                 f"{family} should be unchanged when content is identical")

    def test_identity_member_contract(self):
        """Tarball members match the recorded contract for staged families.

        The contract is a literal in this file, independent of the
        production prebuild and prepack hooks.  A hook change that adds
        an unexpected file (e.g. a planted dist member in
        pi-plugin-prepack.sh) fails this test because the new member
        is not in the contract.
        """
        staged = _preflight_baselines(self, self.STAGE_FAMILIES)
        baselines = _stage["baselines"]
        for family, pkg_dir, npm_name, pre_build in staged:
            with self.subTest(family=family):
                self.assertIn(family, _MEMBER_CONTRACTS,
                              f"no member contract for {family}")
                _check_member_contract(
                    self, family, baselines[family],
                    _MEMBER_CONTRACTS[family])


class _MutationTestBase:
    """Base class for mutation tests.

    Each subclass sets MUTATION_INDEX and STAGE_FAMILIES.  Every
    mutation is split into A/B/C/D Bazel targets whose STAGE_FAMILIES
    are drawn from _GROUPS, ensuring every family is checked while
    each target packs at most two baselines.
    """

    MUTATION_INDEX = None
    STAGE_FAMILIES = None

    @classmethod
    def setUpClass(cls):
        _ensure_stage(stage_families=cls.STAGE_FAMILIES)

    def test_mutation_detects_correct_families(self):
        staged = _preflight_baselines(self, self.STAGE_FAMILIES)
        mutation = MUTATIONS[self.MUTATION_INDEX]
        work = _stage["work"]
        baselines = _stage["baselines"]
        target = work / mutation["file"]
        checkout_hash = _file_hash(CHECKOUT / mutation["file"])

        original = target.read_text()
        result = subprocess.run(
            ["sed", "-i", mutation["sed"], str(target)],
            capture_output=True, text=True)
        self.assertEqual(result.returncode, 0,
                         f"sed failed: {result.stderr}")
        self.assertNotEqual(target.read_text(), original,
                            f"mutation had no effect on {mutation['file']}")
        try:
            actual_changed = set()
            for family, pkg_dir, npm_name, pre_build in staged:
                decision = _run_decision(
                    self, work, baselines[family],
                    pkg_dir, npm_name, pre_build)
                if decision == "changed":
                    actual_changed.add(family)
            expected_in_staged = mutation["expected_changed"] & self.STAGE_FAMILIES
            self.assertEqual(
                actual_changed, expected_in_staged,
                f"Mutation '{mutation['label']}' among staged families "
                f"{sorted(self.STAGE_FAMILIES)}: expected "
                f"{sorted(expected_in_staged)} changed but got "
                f"{sorted(actual_changed)}")
        finally:
            target.write_text(original)

        after_hash = _file_hash(CHECKOUT / mutation["file"])
        self.assertEqual(
            checkout_hash, after_hash,
            f"checkout {mutation['file']} changed during mutation "
            f"(sha256 {checkout_hash[:16]}.. -> {after_hash[:16]}..)")

# ---- Generated identity and mutation test classes ----
# Each (group x identity/mutation) combination becomes its own class so
# Bazel can run them as independent small-test targets.  The matrix
# preserves the existing A/B naming and extends with C/D.

_MUTATION_NAMES = ["Dispatch", "Card", "Phase", "TestFile", "Skill"]

for _gn, _gf in _GROUPS.items():
    _id_cls = f"PackContentIdentityTest{_gn}"
    globals()[_id_cls] = type(_id_cls, (_IdentityTestBase, unittest.TestCase),
                              {"STAGE_FAMILIES": _gf,
                               "__doc__": f"Identity check for group {_gn} families."})

    for _mi, _mn in enumerate(_MUTATION_NAMES):
        _mut_cls = f"PackContentMutation{_mn}Test{_gn}"
        globals()[_mut_cls] = type(
            _mut_cls, (_MutationTestBase, unittest.TestCase),
            {"MUTATION_INDEX": _mi, "STAGE_FAMILIES": _gf,
             "__doc__": f"{MUTATIONS[_mi]['label']} group {_gn}."})

del _gn, _gf, _id_cls, _mi, _mn, _mut_cls


class PackContentControlTest(unittest.TestCase):
    """Non-mutation checks: path triggers, bun resolution, sentinel, workspace links."""

    @classmethod
    def setUpClass(cls):
        _ensure_stage(stage_families=set())
        work = _stage["work"]
        tmpdir = _stage["tmpdir"].name
        cls._installed = Path(tmpdir) / "control-installed"
        if cls._installed.exists():
            shutil.rmtree(cls._installed)
        cls._installed.mkdir()
        subprocess.run(
            ["bash", "-o", "pipefail", "-c",
             "tar -cf - --hard-dereference"
             " --exclude=.git --exclude=node_modules"
             ' -C "$1" . | tar -xf - -C "$2"',
             "_", str(work), str(cls._installed)],
            check=True, capture_output=True)
        subprocess.run(
            ["bun", "install", "--frozen-lockfile", "--ignore-scripts"],
            check=True, capture_output=True,
            cwd=str(cls._installed), timeout=180)

    def test_control_a_path_triggers_would_release_test_file(self):
        """Control (a): with path triggers (the old approach), the test-file
        change would plan a release for families whose paths include pi-shared.
        The content-based decision correctly prevents this."""
        version_args = json.loads(
            (SCRIPTS.parent / "release-version-args.json").read_text())
        test_file = "packages/pi-shared/src/legion-phase-ops.test.ts"
        old_trigger_families = set()
        for family, entry in version_args.items():
            if not entry.get("content_decision"):
                continue
            paths = entry.get("paths", [])
            if any(test_file.startswith(p.rstrip("/") + "/") or test_file == p
                   for p in paths if not p.startswith(":(exclude)")):
                old_trigger_families.add(family)
        self.assertTrue(len(old_trigger_families) > 0,
                        "control (a): the test file should match at least one "
                        "family's paths under the old trigger system")

    def _bun_resolve(self, cwd):
        """Run bun require.resolve from cwd and return the resolved Path."""
        script = cwd / ".test-resolve.ts"
        script.write_text(
            'const resolved = require.resolve("@legion/pi-shared/legion-phase-ops");\n'
            'console.log(resolved);\n'
        )
        try:
            result = subprocess.run(
                ["bun", "run", str(script)],
                capture_output=True, text=True, cwd=str(cwd), timeout=30)
            self.assertEqual(result.returncode, 0,
                             f"bun resolve failed: {result.stderr}")
            return Path(result.stdout.strip())
        finally:
            script.unlink(missing_ok=True)

    def test_bun_negative_control_resolves_outside(self):
        """Negative control: planting an outside target in the copied
        tsconfig alias makes bun resolve to the checkout."""
        installed = self._installed
        pkg_dir = installed / "packages" / "pi-envoy"
        tsconfig = pkg_dir / "tsconfig.json"
        saved = tsconfig.read_text()
        cfg = json.loads(saved)
        cfg["compilerOptions"]["paths"]["@legion/pi-shared/*"] = [
            str(CHECKOUT / "packages" / "pi-shared" / "src" / "*")
        ]
        tsconfig.write_text(json.dumps(cfg, indent=2))
        try:
            resolved = self._bun_resolve(pkg_dir)
            self.assertFalse(
                resolved.is_relative_to(installed),
                f"negative control: should resolve outside copy, got {resolved}")
            self.assertTrue(
                resolved.is_relative_to(CHECKOUT),
                f"negative control: should resolve to checkout, got {resolved}")
        finally:
            tsconfig.write_text(saved)

    def test_bun_positive_resolves_inside_copy(self):
        """Bun resolves a workspace import to the installed baseline."""
        installed = self._installed
        pkg_dir = installed / "packages" / "pi-envoy"
        resolved = self._bun_resolve(pkg_dir)
        self.assertTrue(
            resolved.is_relative_to(installed),
            f"workspace resolved to {resolved}, expected inside {installed}")
        self.assertFalse(
            resolved.is_relative_to(CHECKOUT),
            f"workspace resolved to checkout path {resolved}")

    def test_sentinel_checkout_untouched(self):
        """Sentinel: mutations and builds never touch checkout files."""
        work = _stage["work"]
        marker = work / ".pack-content-test-sentinel"
        marker.write_text("sentinel")
        self.assertFalse(
            (CHECKOUT / ".pack-content-test-sentinel").exists(),
            "sentinel marker leaked from working copy to checkout")
        marker.unlink()
        for mutation in MUTATIONS:
            checkout_file = CHECKOUT / mutation["file"]
            content = checkout_file.read_text()
            self.assertNotIn("MUTATED", content,
                             f"checkout {mutation['file']} has a mutation marker")
            self.assertNotIn("mutation marker", content,
                             f"checkout {mutation['file']} has a mutation marker")

    def test_workspace_links_resolve_inside_copy(self):
        """Installed baseline has private node_modules; workspace
        directories are real copies in the working tree."""
        installed = self._installed
        nm = installed / "node_modules"
        self.assertTrue(nm.is_dir(),
                        "installed baseline should have node_modules")
        self.assertFalse(nm.is_symlink(),
                         "node_modules should be a real directory, not a symlink")
        work = _stage["work"]
        self.assertFalse((work / "node_modules").exists(),
                         "working copy should not have node_modules")
        pkg = json.loads((work / "package.json").read_text())
        for ws in pkg.get("workspaces", []):
            ws_pkg = work / ws / "package.json"
            self.assertTrue(ws_pkg.exists(),
                            f"workspace {ws} has no package.json in the copy")
            self.assertFalse(ws_pkg.is_symlink(),
                             f"{ws}/package.json should be a real copy, not a symlink")

    def test_separate_source_root_resolves_prebuild_from_script_root(self):
        """When RELEASE_SOURCE_ROOT puts the source tree elsewhere, a
        relative --pre-build path must resolve from the script's own root
        (the workflow checkout), not from cwd (the source tree).

        This mirrors the manual worker-image job: the sparse checkout at
        $GITHUB_WORKSPACE holds the scripts, the full source is at
        .release-source, and the step's working-directory is .release-source.
        A relative prebuild that resolves against cwd would find a stale
        or absent copy in the source tree instead of the workflow checkout.
        """
        # Pick pi_envoy -- it has a prebuild and is in group A.
        family_entry = [f for f in FAMILIES if f[0] == "pi_envoy"]
        self.assertEqual(len(family_entry), 1, "pi_envoy not found in FAMILIES")
        _, pkg_dir, npm_name, pre_build = family_entry[0]
        self.assertIsNotNone(pre_build, "pi_envoy must have a prebuild")

        # Build a baseline with the production prebuild.
        _ensure_stage(stage_families={"pi_envoy"})
        baseline_tgz = _stage["baselines"]["pi_envoy"]
        work = _stage["work"]

        # Create a source-only tree that has no prebuild scripts: copy
        # the work tree but remove the .github/scripts/release-pack-
        # prebuild-*.sh files.  This is what the older source checkout
        # looks like in a manual dispatch.
        tmpdir = _stage["tmpdir"].name
        source_only = Path(tmpdir) / "source-only"
        if source_only.exists():
            shutil.rmtree(source_only)
        source_only.mkdir()
        subprocess.run(
            ["bash", "-o", "pipefail", "-c",
             "tar -cf - --hard-dereference"
             " --exclude=.git --exclude=node_modules"
             ' -C "$1" . | tar -xf - -C "$2"',
             "_", str(work), str(source_only)],
            check=True, capture_output=True)
        for pb in source_only.glob(
                ".github/scripts/release-pack-prebuild-*.sh"):
            pb.unlink()

        # Run the decision script with:
        #  - RELEASE_SOURCE_ROOT pointing at the source-only tree
        #  - cwd set to the source-only tree (simulating working-directory)
        #  - a RELATIVE --pre-build path (as release-version-args.json has)
        # The script must find the prebuild from its own $root (work),
        # not from cwd (source-only where the prebuild was removed).
        script = str(work / ".github/scripts/release-pack-decision.sh")
        cmd = [
            "bash", script,
            "--pre-build", pre_build,
            "--previous-tarball", str(baseline_tgz),
            pkg_dir, npm_name,
        ]
        result = subprocess.run(
            cmd, capture_output=True, text=True,
            cwd=str(source_only), timeout=180,
            env={**subprocess.os.environ,
                 "RELEASE_SOURCE_ROOT": str(source_only)})
        self.assertEqual(
            result.returncode, 0,
            f"decision script failed with separate source root "
            f"(should resolve prebuild from script root, not cwd): "
            f"{result.stderr}")
        decision = result.stdout.strip().split("\n")[-1]
        self.assertEqual(
            decision, "unchanged",
            f"pi_envoy identity with separate source root should be "
            f"unchanged, got {decision}")

    def test_missing_baseline_one_family_fails(self):
        """Removing the last family's baseline raises AssertionError before
        any decision runs, proving the preflight checks the entire list."""
        test_group = _GROUPS["A"]
        _ensure_stage(stage_families=test_group)
        baselines = _stage["baselines"]
        staged = [f for f in FAMILIES if f[0] in test_group]
        # Last family in group order: earlier families have baselines,
        # so only a full-list preflight catches this.
        victim = staged[-1][0]
        # Preflight: every required key is present.
        for family, _, _, _ in staged:
            self.assertIn(family, baselines,
                          f"preflight: {family} baseline missing before test")
        saved = dict(baselines)
        try:
            del baselines[victim]
            remaining = {k for k in baselines if k in test_group}
            self.assertEqual(len(remaining), len(test_group) - 1,
                             f"expected {len(test_group) - 1} baselines after "
                             f"removing {victim}")
            Ident = type("_Id", (_IdentityTestBase, unittest.TestCase),
                         {"STAGE_FAMILIES": test_group})
            with self.assertRaisesRegex(AssertionError, f"no baseline for {victim}"):
                Ident("test_identity_unchanged").test_identity_unchanged()
            Mut = type("_Mu", (_MutationTestBase, unittest.TestCase),
                       {"STAGE_FAMILIES": test_group, "MUTATION_INDEX": 0})
            with self.assertRaisesRegex(AssertionError, f"no baseline for {victim}"):
                Mut("test_mutation_detects_correct_families").test_mutation_detects_correct_families()
        finally:
            _stage["baselines"] = saved

    def test_missing_baseline_all_families_fails(self):
        """Removing every baseline raises AssertionError naming the first
        missing family."""
        test_group = _GROUPS["A"]
        _ensure_stage(stage_families=test_group)
        baselines = _stage["baselines"]
        staged = [f for f in FAMILIES if f[0] in test_group]
        first_victim = staged[0][0]
        # Preflight: every required key is present.
        for family, _, _, _ in staged:
            self.assertIn(family, baselines,
                          f"preflight: {family} baseline missing before test")
        saved = dict(baselines)
        try:
            for family, _, _, _ in staged:
                del baselines[family]
            self.assertEqual(
                len({k for k in baselines if k in test_group}), 0,
                "expected no group A baselines after clearing")
            Ident = type("_Id", (_IdentityTestBase, unittest.TestCase),
                         {"STAGE_FAMILIES": test_group})
            with self.assertRaisesRegex(AssertionError, f"no baseline for {first_victim}"):
                Ident("test_identity_unchanged").test_identity_unchanged()
            Mut = type("_Mu", (_MutationTestBase, unittest.TestCase),
                       {"STAGE_FAMILIES": test_group, "MUTATION_INDEX": 0})
            with self.assertRaisesRegex(AssertionError, f"no baseline for {first_victim}"):
                Mut("test_mutation_detects_correct_families").test_mutation_detects_correct_families()
        finally:
            _stage["baselines"] = saved


if __name__ == "__main__":
    unittest.main()
