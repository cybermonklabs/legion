import atexit
import hashlib
import json
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tarfile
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
# Map each family to the slug that plugin-skills.ts uses when scanning
# skills/*/SKILL.md front matter.  The identity test replicates that
# scan in Python so it never calls the production TypeScript.
_FAMILY_PLUGIN_SLUG = {
    "pi_envoy":           "pi-envoy",
    "pi_legion":          "pi-legion",
    "pi_dispatch":        "pi-dispatch",
    "pi_cipher":          "pi-cipher",
    "claude_envoy":       "claude-envoy",
    "codex_envoy":        "codex-envoy",
    "claude_code_cipher": "claude-code-cipher",
    "codex_cipher":       "codex-cipher",
}

# Families whose prepack is scripts/pi-plugin-prepack.sh.
# These stage skills from skills/ into dist/skills/.
_PI_PREPACK_FAMILIES = frozenset({
    "pi_envoy", "pi_legion", "pi_dispatch", "pi_cipher",
})

# Families whose prepack is scripts/fronted-pack-skills.sh.
# These stage skills into skills/ (not dist/skills/).
_FRONTED_PREPACK_FAMILIES = frozenset({
    "claude_code_cipher", "codex_cipher",
})

# Families using scripts/pack-skills.sh (stages into skills/).
_PACK_SKILLS_FAMILIES = frozenset({
    "claude_envoy", "codex_envoy",
})

_FRONT_MATTER_RE = re.compile(r'^---\r?\n(.*?)\r?\n---\r?\n', re.DOTALL)
_PLUGINS_RE = re.compile(r'^metadata:\s*\n\s+plugins:\s+(.+)$', re.MULTILINE)

# ---- Hook fixture: a controlled archive for complete verification ----
# Every byte below is fixed, so the test can compute expected SHA-256
# digests without calling any production hook.  The fixture uses the
# pi-cipher name (no build step in pi-plugin-prepack.sh), but adds a
# bin/ directory so the test covers executable-mode preservation.
#
# A modification to pi-plugin-prepack.sh that adds a file (dist/extra.js),
# changes existing bytes, alters modes, or adds a skill produces an
# archive member set, hash set or mode set that differs from the computed
# expectation, failing the test.

_FIXTURE_PACKAGE_JSON = json.dumps({
    "name": "@sjawhar/pi-cipher",
    "version": "0.0.0",
    "license": "Apache-2.0",
    "type": "module",
    "omp": {"skills": ["dist/skills"]},
    "files": ["dist/skills", "bin"],
    "scripts": {
        "prepack": "../../scripts/pi-plugin-prepack.sh",
        "postpack": "rm -rf dist/skills",
    },
}, indent=2, sort_keys=True) + "\n"

_FIXTURE_README = "# pi-cipher fixture\nDeterministic test package.\n"

_FIXTURE_SKILL_MD = (
    "---\n"
    "metadata:\n"
    "  plugins: pi-cipher\n"
    "---\n"
    "# Hook-fixture skill\n"
    "Content verified byte-for-byte by the hook-fixture test.\n"
)

_FIXTURE_BIN_SCRIPT = "#!/usr/bin/env bash\necho fixture\n"

# Skill name used by the fixture.  Must not collide with a real skill.
_FIXTURE_SKILL_NAME = "pack-content-fixture"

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


def _tarball_manifest(tgz_path):
    """Extract a tarball and return ``{path: (sha256_hex, octal_mode)}``
    for every regular file and ``{path: (None, octal_mode)}`` for every
    directory.  Uses the Python ``tarfile`` module so the manifest is
    computed entirely in this test, independent of any shell code.
    """
    manifest = {}
    with tarfile.open(str(tgz_path), "r:gz") as tf:
        for member in tf.getmembers():
            mode = oct(stat.S_IMODE(member.mode))
            if member.isfile():
                f = tf.extractfile(member)
                digest = hashlib.sha256(f.read()).hexdigest()
                manifest[member.name] = (digest, mode)
            elif member.isdir():
                manifest[member.name.rstrip("/") + "/"] = (None, mode)
    return manifest


def _skills_for_plugin(work, plugin_slug):
    """Return the sorted, deduplicated skill names a plugin ships.

    Replicates the logic of ``scripts/plugin-skills.ts`` and the
    ``pi-plugin-prepack.sh`` ``plugin()`` function in pure Python so
    the identity test never calls the production TypeScript or shell.

    Sources:
      1. ``skills/*/SKILL.md`` front matter: a ``metadata.plugins``
         line naming *plugin_slug* includes that skill.
      2. For *pi-legion* only: ``packages/pi-shared/src/role-skills.json``
         contributes additional skills via the ``.legion`` arrays of its
         role objects (matching the ``jq '[.[] | objects | .legion]``
         pattern in ``pi-plugin-prepack.sh`` line 24).
    """
    skills_dir = work / "skills"
    result_set = set()

    # Front-matter scan (all families).
    for entry in sorted(skills_dir.iterdir()):
        if not entry.is_dir():
            continue
        skill_md = entry / "SKILL.md"
        if not skill_md.is_file():
            continue
        text = skill_md.read_text(errors="replace")
        fm = _FRONT_MATTER_RE.match(text)
        if fm is None:
            continue
        pm = _PLUGINS_RE.search(fm.group(1))
        if pm is None:
            continue
        if plugin_slug in pm.group(1).split():
            result_set.add(entry.name)

    # Role-skills.json (pi-legion only, matching prepack line 24).
    if plugin_slug == "pi-legion":
        role_skills_path = (work / "packages" / "pi-shared"
                            / "src" / "role-skills.json")
        if role_skills_path.is_file():
            data = json.loads(role_skills_path.read_text())
            for obj in data:
                if isinstance(obj, dict) and "legion" in obj:
                    legion = obj["legion"]
                    if isinstance(legion, list):
                        result_set.update(legion)

    return sorted(result_set)


def _verify_skills_in_tarball(test_case, work, family, tgz_path,
                               skills_prefix, pkg_dir):
    """Verify the tarball's staged skills match the working copy.

    ``skills_prefix`` is the tarball-internal path to the skills directory,
    e.g. ``"package/dist/skills"`` for pi-plugin-prepack families or
    ``"package/skills"`` for fronted-pack / claude-envoy families.
    ``pkg_dir`` is the package directory (relative to work), used for
    families that also ship "own" skills from ``<pkg>/skills/``.

    Checks:
      1. The set of skill directories matches what the Python front-matter
         scan and own-skill scan find (independent of production scripts).
      2. Every regular file under each skill directory has the same sha256
         as the corresponding file in the working copy (content identity).
      3. Regular-file modes are ``0o644`` and directory modes are ``0o755``
         — the values ``chmod -R go-w,a+rX`` produces on files owned by
         the packing user.
      4. No extra files exist under any skill directory in the tarball.
    """
    slug = _FAMILY_PLUGIN_SLUG[family]
    expected_skills = set(_skills_for_plugin(work, slug))

    # For families with their own skills/ directory (e.g. claude_envoy),
    # add entries from <pkg_dir>/skills/ that are directories or symlinks
    # to directories.  These are "own" skills shipped by the package.
    pkg_skills_dir = work / pkg_dir / "skills"
    if pkg_skills_dir.is_dir():
        for entry in pkg_skills_dir.iterdir():
            # Entries are symlinks (to ../../../skills/<name>) or dirs.
            # In the staged tree the symlinks may be resolved or still
            # be links; either way, the name is the skill name.
            if entry.name == ".gitkeep":
                continue
            if entry.is_dir():
                expected_skills.add(entry.name)

    expected_skills_sorted = sorted(expected_skills)
    test_case.assertTrue(
        expected_skills_sorted,
        f"{family}: independent scan found 0 skills for {slug}; "
        f"every plugin must ship at least one skill")

    manifest = _tarball_manifest(tgz_path)

    # Collect the skill names present in the tarball.
    prefix = skills_prefix.rstrip("/") + "/"
    tarball_skill_names = set()
    for path in manifest:
        if not path.startswith(prefix):
            continue
        rest = path[len(prefix):]
        if "/" in rest:
            tarball_skill_names.add(rest.split("/")[0])
        elif rest and not rest.endswith("/"):
            tarball_skill_names.add(rest)

    # 1. Skill set must match.
    test_case.assertEqual(
        sorted(tarball_skill_names), expected_skills_sorted,
        f"{family}: tarball skill set differs from independent scan")

    # 2 + 3. Content hashes and modes for every file under each skill.
    for skill_name in expected_skills_sorted:
        source_dir = work / "skills" / skill_name
        tarball_prefix_skill = f"{prefix}{skill_name}/"

        # Walk the source skill directory to get expected files.
        for src_file in sorted(source_dir.rglob("*")):
            rel = src_file.relative_to(source_dir)
            tarball_path = f"{tarball_prefix_skill}{rel}"

            if src_file.is_file():
                expected_hash = hashlib.sha256(
                    src_file.read_bytes()).hexdigest()
                test_case.assertIn(
                    tarball_path, manifest,
                    f"{family}: skill file {tarball_path} missing "
                    f"from tarball")
                actual_hash, actual_mode = manifest[tarball_path]
                test_case.assertEqual(
                    actual_hash, expected_hash,
                    f"{family}: {tarball_path} content differs from "
                    f"working copy {src_file}")
                test_case.assertEqual(
                    actual_mode, "0o644",
                    f"{family}: {tarball_path} mode {actual_mode} "
                    f"is not 0o644")

            elif src_file.is_dir():
                dir_path = tarball_path.rstrip("/") + "/"
                test_case.assertIn(
                    dir_path, manifest,
                    f"{family}: skill directory {dir_path} missing "
                    f"from tarball")
                _, actual_mode = manifest[dir_path]
                test_case.assertEqual(
                    actual_mode, "0o755",
                    f"{family}: {dir_path} mode {actual_mode} "
                    f"is not 0o755")

        # Verify no extra files under this skill in the tarball.
        tarball_entries = {p for p in manifest
                          if p.startswith(tarball_prefix_skill)}
        source_entries = set()
        for src_file in source_dir.rglob("*"):
            rel = src_file.relative_to(source_dir)
            if src_file.is_dir():
                source_entries.add(f"{tarball_prefix_skill}{rel}/")
            else:
                source_entries.add(f"{tarball_prefix_skill}{rel}")
        extra = tarball_entries - source_entries
        test_case.assertEqual(
            extra, set(),
            f"{family}: tarball has extra entries under {skill_name}: "
            f"{sorted(extra)}")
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
    and prepack hooks.  The comparison must return "unchanged" (determinism
    check via release-pack-decision.sh).

    Independently, the tarball's staged skills are verified against the
    working copy by a pure-Python front-matter scan.  This catches:

      - A skill added or removed by a prepack change (skill-set mismatch).
      - A skill file's bytes altered by the hook (sha256 mismatch against
        the working copy's ``skills/<name>/`` tree).
      - File modes changed by the hook (must be 0644 for files, 0755 for
        directories — the modes ``chmod -R go-w,a+rX`` produces).
      - Any extra file planted under a skill directory (unexpected member).

    The reference is the working copy's skills directory and fixed mode
    constants, both read by this test file — never by the hooks under test.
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

    def test_identity_skills_independent(self):
        """Tarball skills match the working copy (independent of hooks).

        Verifies members, content hashes and modes of every file under
        the skills directory in the tarball against the working copy's
        ``skills/`` tree and fixed mode constants.  The reference bytes
        come from Python reading the staged work tree directly; the
        reference modes are ``0o644`` / ``0o755`` literals.  Neither
        source depends on the prepack or prebuild hooks.
        """
        staged = _preflight_baselines(self, self.STAGE_FAMILIES)
        work = _stage["work"]
        baselines = _stage["baselines"]
        for family, pkg_dir, npm_name, pre_build in staged:
            with self.subTest(family=family):
                if family in _PI_PREPACK_FAMILIES:
                    skills_prefix = "package/dist/skills"
                elif family in _FRONTED_PREPACK_FAMILIES | _PACK_SKILLS_FAMILIES:
                    skills_prefix = "package/skills"
                else:
                    continue
                _verify_skills_in_tarball(
                    self, work, family, baselines[family],
                    skills_prefix, pkg_dir)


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


class PackContentHookFixtureTest(unittest.TestCase):
    """Verify the shared prepack hook with a controlled fixture package.

    Creates a minimal pi-cipher fixture with a known skill and a bin/
    script, packs it through the real ``pi-plugin-prepack.sh``, and
    checks every member of the resulting archive against the expected
    paths, SHA-256 digests and modes.  No build step runs (pi-cipher
    has ``entry=`` in ``pi-plugin-prepack.sh``).

    This covers mutations that fall outside the skills prefix:

      - A file planted in ``dist/`` (e.g. ``dist/extra.js``) is an
        unexpected archive member.
      - Changed bytes in any shipped file produce a SHA-256 mismatch.
      - A mode change (e.g. removing the execute bit on ``bin/cipher``)
        is a mode mismatch against the expected ``0o755``.
      - An added skill is an unexpected member under ``dist/skills/``.
    """

    @classmethod
    def setUpClass(cls):
        _ensure_stage(stage_families=set())
        cls._work = _stage["work"]
        cls._tmpdir = _stage["tmpdir"].name

    def _build_fixture_and_pack(self):
        """Create the fixture, run the hook, pack, return the tarball path."""
        work = self._work
        tmpdir = self._tmpdir

        # Create a fixture skill in the work tree's skills/ directory.
        skill_dir = work / "skills" / _FIXTURE_SKILL_NAME
        skill_dir.mkdir(parents=True, exist_ok=True)
        (skill_dir / "SKILL.md").write_text(_FIXTURE_SKILL_MD)

        # Create the fixture package at the same depth as plugins/pi-cipher
        # so the ../../scripts/ relative path in prepack resolves correctly.
        fixture_pkg = work / "plugins" / "pi-cipher-fixture"
        if fixture_pkg.exists():
            shutil.rmtree(fixture_pkg)
        fixture_pkg.mkdir(parents=True)
        (fixture_pkg / "package.json").write_text(_FIXTURE_PACKAGE_JSON)
        (fixture_pkg / "README.md").write_text(_FIXTURE_README)
        bin_dir = fixture_pkg / "bin"
        bin_dir.mkdir()
        bin_script = bin_dir / "cipher"
        bin_script.write_text(_FIXTURE_BIN_SCRIPT)
        bin_script.chmod(0o755)

        # Pack: create an isolated copy (like _pack_family), install,
        # stamp version, then bun pm pack (which runs the prepack).
        iso_dir = Path(tmpdir) / "fixture-isolated"
        if iso_dir.exists():
            shutil.rmtree(iso_dir)
        iso_dir.mkdir()
        subprocess.run(
            ["bash", "-o", "pipefail", "-c",
             "tar -cf - --hard-dereference"
             " --exclude=.git --exclude=node_modules"
             ' -C "$1" . | tar -xf - -C "$2"',
             "_", str(work), str(iso_dir)],
            check=True, capture_output=True)

        # Install so plugin-skills.ts can resolve its imports.
        subprocess.run(
            ["bun", "install", "--frozen-lockfile", "--ignore-scripts"],
            check=True, capture_output=True,
            cwd=str(iso_dir), timeout=180)

        iso_pkg = iso_dir / "plugins" / "pi-cipher-fixture"

        # Stamp version (matching _pack_family).
        manifest = iso_pkg / "package.json"
        stamp = subprocess.run(
            ["jq", "--arg", "v", "0.0.1-fixture",
             '.version = $v'],
            input=manifest.read_text(),
            capture_output=True, text=True, check=True)
        manifest.write_text(stamp.stdout)

        dest = Path(tmpdir) / "fixture-tarballs"
        dest.mkdir(exist_ok=True)
        # Clear any previous tarball.
        for old in dest.glob("*.tgz"):
            old.unlink()

        result = subprocess.run(
            ["bun", "pm", "pack", "--destination", str(dest)],
            capture_output=True, text=True,
            cwd=str(iso_pkg), timeout=120)
        self.assertEqual(
            result.returncode, 0,
            f"fixture pack failed: {result.stderr}")

        tarballs = list(dest.glob("*.tgz"))
        self.assertEqual(len(tarballs), 1,
                         f"expected 1 tarball, got {len(tarballs)}")
        return tarballs[0]

    def _expected_manifest(self, stamped_package_json_bytes):
        """Return the expected ``{path: (sha256_hex, mode_octal)}`` dict.

        ``stamped_package_json_bytes`` is the package.json content AFTER
        the jq version stamp, which the test reads from the isolated tree.
        """
        def _h(text_or_bytes):
            if isinstance(text_or_bytes, str):
                text_or_bytes = text_or_bytes.encode()
            return hashlib.sha256(text_or_bytes).hexdigest()

        return {
            "package/":                             (None,                    "0o755"),
            "package/package.json":                 (_h(stamped_package_json_bytes), "0o644"),
            "package/README.md":                    (_h(_FIXTURE_README),     "0o644"),
            "package/bin/":                         (None,                    "0o755"),
            "package/bin/cipher":                   (_h(_FIXTURE_BIN_SCRIPT), "0o755"),
            "package/dist/":                        (None,                    "0o755"),
            "package/dist/skills/":                 (None,                    "0o755"),
            f"package/dist/skills/{_FIXTURE_SKILL_NAME}/":
                                                    (None,                    "0o755"),
            f"package/dist/skills/{_FIXTURE_SKILL_NAME}/SKILL.md":
                                                    (_h(_FIXTURE_SKILL_MD),   "0o644"),
        }

    def test_hook_fixture_complete_archive(self):
        """The complete archive of a controlled fixture matches the
        independently computed expected manifest.

        Every member's path, SHA-256 digest (files) and mode is checked.
        No prefix filtering: a file planted anywhere in the archive by
        a hook change fails.
        """
        tgz_path = self._build_fixture_and_pack()
        actual = _tarball_manifest(tgz_path)

        # Read the stamped package.json from the isolated tree to get
        # the expected digest (the jq stamp changes the content).
        tmpdir = self._tmpdir
        stamped_pj = (Path(tmpdir) / "fixture-isolated" / "plugins"
                      / "pi-cipher-fixture" / "package.json").read_bytes()

        expected = self._expected_manifest(stamped_pj)

        # 1. No unexpected members.
        extra = set(actual) - set(expected)
        self.assertEqual(
            extra, set(),
            f"fixture archive has unexpected members (a hook change "
            f"planted files outside the expected set): {sorted(extra)}")

        # 2. No missing members.
        missing = set(expected) - set(actual)
        self.assertEqual(
            missing, set(),
            f"fixture archive is missing expected members: {sorted(missing)}")

        # 3. Every member's digest and mode match.
        for path in sorted(expected):
            exp_hash, exp_mode = expected[path]
            act_hash, act_mode = actual[path]
            if exp_hash is not None:
                self.assertEqual(
                    act_hash, exp_hash,
                    f"fixture: {path} SHA-256 differs — the hook "
                    f"changed the file's bytes")
            self.assertEqual(
                act_mode, exp_mode,
                f"fixture: {path} mode {act_mode} differs from "
                f"expected {exp_mode}")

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
