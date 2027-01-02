import atexit
import functools
import hashlib
import json
import os
from pathlib import Path
import re
import resource
import shutil
import stat
import subprocess
import tarfile
import tempfile
import time
import unittest


SCRIPTS = Path(__file__).resolve().parent
CHECKOUT = SCRIPTS.parent.parent


def _phase_usage():
    return tuple(sum(getattr(resource.getrusage(who), field)
                     for who in (resource.RUSAGE_SELF, resource.RUSAGE_CHILDREN))
                 for field in ("ru_utime", "ru_stime"))


def _timed_phase(function):
    @functools.wraps(function)
    def timed(*args, **kwargs):
        started = time.monotonic()
        user_before, sys_before = _phase_usage()
        try:
            return function(*args, **kwargs)
        finally:
            user_after, sys_after = _phase_usage()
            print(f"PACK_PHASE {function.__name__} {time.monotonic() - started:.6f} "
                  f"{user_after - user_before:.6f} {sys_after - sys_before:.6f}",
                  flush=True)

    return timed


def _decision_phases(stderr):
    for line in stderr.splitlines():
        if line.startswith("PACK_DECISION_PHASE "):
            print(line, flush=True)


def _file_hash(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


@_timed_phase
def _copy_tree(src, dst):
    """Copy *src* into *dst* excluding ``.git`` and ``node_modules`` at any depth.

    Symlinks are preserved (including dangling ones), hard links are broken
    into independent files, and permissions are kept.  Matches the semantics
    of the ``python3 -c 'shutil.copytree ...'`` call in
    release-pack-decision.sh.
    """
    shutil.copytree(
        src, dst, symlinks=True, dirs_exist_ok=True,
        ignore=shutil.ignore_patterns(".git", "node_modules"))


def _make_writable(root):
    """Add user-write permission to every regular file and directory under *root*.

    Bazel remote runfiles are read-only.  Private staging copies
    preserve those permissions, so mutations, stamps and prebuilds
    fail with PermissionError.  This adds ``S_IWUSR`` to each
    non-symlink entry without changing executable bits or group/other
    permissions.  Symlinks are left untouched.
    """
    for dirpath, dirnames, filenames in os.walk(root):
        dp = Path(dirpath)
        if not dp.is_symlink():
            dp.chmod(dp.stat().st_mode | stat.S_IWUSR)
        # Skip symlinked directories so we never chmod through them.
        dirnames[:] = [d for d in dirnames if not (dp / d).is_symlink()]
        for fn in filenames:
            fp = dp / fn
            if not fp.is_symlink():
                fp.chmod(fp.stat().st_mode | stat.S_IWUSR)


def _normalize_skill_modes(root):
    """Strip execute bits from shared skill data under *root*/skills/.

    Git tracks every file under skills/ as 100644 (non-executable).
    Bazel runfiles may mark them executable.  ``_make_writable`` adds
    ``S_IWUSR`` but preserves the execute bit, so ``cp -R`` and
    ``chmod -R go-w,a+rX`` in the prepack hooks propagate the
    spurious mode into tarballs.  This walks only the shared skills
    directory and sets each non-symlink regular file to ``0o644``.
    """
    skills_dir = Path(root) / "skills"
    if not skills_dir.is_dir():
        return
    for dirpath, dirnames, filenames in os.walk(skills_dir):
        dp = Path(dirpath)
        dirnames[:] = [d for d in dirnames if not (dp / d).is_symlink()]
        for fn in filenames:
            fp = dp / fn
            if not fp.is_symlink():
                fp.chmod(0o644)


@_timed_phase
def _install_dependencies(target_dir):
    """Install workspace dependencies into *target_dir* from the declared archive.

    When the Bazel ``bun_checkout_lazy`` tool provides a hermetic install
    archive through ``LEGION_LAZY_BUN_CHECKOUT_INSTALL``, the archive is
    published into *target_dir* without network access.  Otherwise falls back
    to ``bun install --frozen-lockfile --ignore-scripts``.

    Raises ``RuntimeError`` on failure, with the operation name and return code
    but no raw subprocess output.
    """
    install = os.environ.get("LEGION_LAZY_BUN_CHECKOUT_INSTALL")
    tool = os.environ.get("LEGION_LAZY_BUN_CHECKOUT_TOOL")
    if install or tool:
        if not install or not tool:
            have = "LEGION_LAZY_BUN_CHECKOUT_INSTALL" if install else "LEGION_LAZY_BUN_CHECKOUT_TOOL"
            miss = "LEGION_LAZY_BUN_CHECKOUT_TOOL" if install else "LEGION_LAZY_BUN_CHECKOUT_INSTALL"
            raise RuntimeError(
                f"bun_checkout_lazy: {have} is set but {miss} is not")
        result = subprocess.run(
            ["bash", tool, "publish", install, str(target_dir)],
            capture_output=True, cwd=str(target_dir), timeout=180)
        if result.returncode != 0:
            raise RuntimeError(
                f"bun-checkout.sh publish failed in {target_dir} "
                f"(exit {result.returncode})")
    else:
        result = subprocess.run(
            ["bun", "install", "--frozen-lockfile", "--ignore-scripts"],
            capture_output=True, cwd=str(target_dir), timeout=180)
        if result.returncode != 0:
            raise RuntimeError(
                f"bun install --frozen-lockfile failed in {target_dir} "
                f"(exit {result.returncode})")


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

# Families whose prebuild runs codexSkill (packages/claude-envoy/scripts/build.ts).
# The conversion strips ``disable-model-invocation`` from SKILL.md front matter
# and, when the value is ``true``, generates ``agents/openai.yaml``.
_CODEX_FAMILIES = frozenset({"codex_envoy"})

# Mirror of CODEX_EXPLICIT_SKILLS from build.ts.  Skills that set
# ``disable-model-invocation: true`` must have an entry here so the test
# can independently compute the expected ``agents/openai.yaml`` content.
_CODEX_EXPLICIT_SKILLS = {
    "thermonuclear-code-quality": {
        "displayName": "Thermonuclear Code Quality",
        "shortDescription": "Deep maintainability audit of a branch or PR diff",
    },
    "thermonuclear-deep-review": {
        "displayName": "Thermonuclear Deep Review",
        "shortDescription": "Deep correctness and security review of a diff",
    },
}

_FRONT_MATTER_PAT = re.compile(r'^---\n([\s\S]*?)\n---\n')
_DISABLE_MODEL_PAT = re.compile(r'^disable-model-invocation\s*:')


def _codex_skill_convert(name, source):
    """Replicate the ``codexSkill`` transformation from build.ts.

    Returns ``(converted_skill_text, openai_yaml_text_or_None)``.
    The transformation strips the ``disable-model-invocation`` line from
    the front matter.  When the stripped value is ``"true"``, an
    ``openai.yaml`` payload is returned as well.
    """
    match = _FRONT_MATTER_PAT.match(source)
    if match is None:
        raise ValueError(f"skill {name} has no frontmatter")
    fm_body = match.group(1)
    lines = fm_body.split("\n")
    field_line = None
    for line in lines:
        if _DISABLE_MODEL_PAT.match(line):
            field_line = line
            break
    if field_line is None:
        return source, None
    value = field_line[field_line.index(":") + 1:].strip()
    if value not in ("true", "false"):
        raise ValueError(
            f"skill {name} sets disable-model-invocation to "
            f"{value}, not true or false")
    kept = [l for l in lines if l != field_line]
    skill = f"---\n" + "\n".join(kept) + f"\n---\n{source[len(match.group(0)):]}"
    if value == "false":
        return skill, None
    shown = _CODEX_EXPLICIT_SKILLS.get(name)
    if shown is None:
        raise ValueError(
            f"skill {name} sets disable-model-invocation: true "
            f"but _CODEX_EXPLICIT_SKILLS has no entry for it")
    openai_yaml = (
        "interface:\n"
        f'  display_name: {json.dumps(shown["displayName"])}\n'
        f'  short_description: {json.dumps(shown["shortDescription"])}\n'
        "policy:\n"
        "  allow_implicit_invocation: false\n"
    )
    return skill, openai_yaml

# ---- Hook fixture: a controlled archive for complete verification ----
# Every byte below is fixed, so the test can compute expected SHA-256
# digests without calling any production hook.  The fixture uses the
# pi-cipher name (no build step in pi-plugin-prepack.sh), but adds a
# bin/ directory and a pre-existing dist file so the test covers
# executable-mode preservation and content verification outside skills.
#
# The fixture runs in a dedicated minimal tree with only the two scripts
# the hook needs (pi-plugin-prepack.sh and plugin-skills.ts) and the
# single fixture skill, so it never sees live skills.

_FIXTURE_PACKAGE_JSON = json.dumps({
    "name": "@sjawhar/pi-cipher",
    "version": "0.0.0",
    "license": "Apache-2.0",
    "type": "module",
    "omp": {"skills": ["dist/skills"]},
    "files": ["dist", "bin"],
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

_FIXTURE_ENTRY_JS = "// fixture dist entry\nexport default {};\n"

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

# Eight disjoint groups whose union is every family.  Each mutation and
# identity test is split into A-H targets so that every family is
# checked for every mutation while each target packs exactly one
# baseline and runs exactly one decision.
_ALL_FAMILY_NAMES = frozenset(f[0] for f in FAMILIES)
_GROUPS = {
    "A": frozenset({"pi_envoy"}),
    "B": frozenset({"pi_legion"}),
    "C": frozenset({"pi_dispatch"}),
    "D": frozenset({"claude_envoy"}),
    "E": frozenset({"codex_envoy"}),
    "F": frozenset({"pi_cipher"}),
    "G": frozenset({"claude_code_cipher"}),
    "H": frozenset({"codex_cipher"}),
}
# Two-family set for the missing-baseline control, independent of
# the partition layout above.
_CONTROL_PAIR = frozenset({"pi_envoy", "pi_cipher"})
assert frozenset().union(*_GROUPS.values()) == _ALL_FAMILY_NAMES, (
    f"groups do not cover all families: "
    f"missing {_ALL_FAMILY_NAMES - frozenset().union(*_GROUPS.values())}")
for _ga, _fa in _GROUPS.items():
    for _gb, _fb in _GROUPS.items():
        if _ga < _gb:
            assert _fa & _fb == set(), f"groups {_ga} and {_gb} overlap: {_fa & _fb}"


@_timed_phase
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

    _make_writable(work)

    _normalize_skill_modes(work)

    # When Bazel resolves directory symlinks into declared files, the
    # entries under packages/claude-envoy/skills/ that are relative
    # links to skills/<name> in a real checkout become ordinary
    # directories with copies.  Restore each one that is byte-identical
    # to its canonical skill; refuse a directory that diverges.
    def _dir_inventory(root):
        """Map every entry under *root* to its type and content."""
        items = {}
        for p in sorted(root.rglob("*")):
            rel = p.relative_to(root)
            if p.is_symlink():
                items[rel] = ("link", os.readlink(p))
            elif p.is_file():
                items[rel] = ("file", p.read_bytes())
            elif p.is_dir():
                items[rel] = ("dir",)
            else:
                raise RuntimeError(f"unsupported entry {p}")
        return items

    _claude_skills = work / "packages" / "claude-envoy" / "skills"
    if _claude_skills.is_dir() and not _claude_skills.is_symlink():
        for _entry in sorted(_claude_skills.iterdir()):
            if _entry.is_symlink():
                continue
            if not _entry.is_dir():
                raise RuntimeError(
                    f"packages/claude-envoy/skills/{_entry.name}: "
                    f"expected a directory or symlink, found a file")
            _canonical = work / "skills" / _entry.name
            if not _canonical.is_dir() or _canonical.is_symlink():
                raise RuntimeError(
                    f"packages/claude-envoy/skills/{_entry.name}: "
                    f"no canonical skills/{_entry.name} directory")
            if _dir_inventory(_entry) != _dir_inventory(_canonical):
                raise RuntimeError(
                    f"packages/claude-envoy/skills/{_entry.name}: "
                    f"content differs from skills/{_entry.name}")
            _link_target = os.path.relpath(_canonical, _entry.parent)
            shutil.rmtree(_entry)
            _entry.symlink_to(_link_target)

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
            (ws_dir / "package.json").chmod((ws_dir / "package.json").stat().st_mode | stat.S_IWUSR)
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
                    dep_target.chmod(dep_target.stat().st_mode | stat.S_IWUSR)

    return work


@_timed_phase
def _pack_family(work, tmpdir_path, pkg_dir, pre_build, dest):
    """Pack a package using the same steps as release-pack-decision.sh.

    Creates an isolated copy of the staged tree (matching the decision
    script's tar pipe), installs workspace dependencies from the declared
    archive (or ``bun install`` outside the harness), stamps version and
    repository.url, runs the production prebuild, and packs with bun pm
    pack.  The staged work tree is not modified.
    """
    version = "0.0.1"
    rel_pkg = str(pkg_dir.relative_to(work))
    isolated = Path(tmpdir_path) / f"isolated-{pkg_dir.name}"
    if isolated.exists():
        shutil.rmtree(isolated)
    isolated.mkdir()
    staging = Path(tmpdir_path) / f"staging-{pkg_dir.name}"
    staging.mkdir(exist_ok=True)

    _copy_tree(work, isolated)

    # Install workspace dependencies so symlinks resolve within the isolated
    # tree.  Uses the declared bun_checkout archive when available (hermetic,
    # no network), falling back to bun install for local development.
    _install_dependencies(isolated)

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


@_timed_phase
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
    _decision_phases(result.stderr)
    test_case.assertEqual(result.returncode, 0,
                          f"decision script failed: {result.stderr}")
    return result.stdout.strip().split("\n")[-1]


def _tarball_manifest(tgz_path):
    """Return ``{path: (sha256_hex, octal_mode)}`` for every regular file.

    Directory entries are ignored because bun pm pack omits them for
    some packages.  Uses the Python ``tarfile`` module so the manifest
    is computed entirely in this test, independent of any shell code.
    """
    manifest = {}
    with tarfile.open(str(tgz_path), "r:gz") as tf:
        for member in tf.getmembers():
            if not member.isfile():
                continue
            mode = oct(stat.S_IMODE(member.mode))
            f = tf.extractfile(member)
            digest = hashlib.sha256(f.read()).hexdigest()
            manifest[member.name] = (digest, mode)
    return manifest


def _verify_skills_in_tarball(test_case, work, family, tgz_path,
                               skills_prefix):
    """Verify skill files in the tarball match the working copy.

    ``skills_prefix`` is the tarball-internal path to the skills directory,
    e.g. ``"package/dist/skills"`` for pi-plugin-prepack families or
    ``"package/skills"`` for fronted-pack / claude-envoy families.

    For each skill found in the tarball, the test verifies:
      1. Every regular file's SHA-256 matches the corresponding source
         in ``work/skills/<name>/`` (content identity), accounting for
         the Codex conversion when ``family`` is a Codex family.
      2. Every regular file's mode is ``0o644`` (the value
         ``chmod -R go-w,a+rX`` produces on regular files).
      3. No extra files exist in the tarball's skill directory beyond
         what the working copy (and any generated files) contains.

    For Codex families the ``codexSkill`` transformation from
    ``packages/claude-envoy/scripts/build.ts`` is replicated
    independently: the ``disable-model-invocation`` line is stripped
    from SKILL.md front matter, and when its value is ``true`` the
    expected ``agents/openai.yaml`` content is verified.

    The test does not predict which skills should be present; that is
    covered by the fixture test (shared hook) and the determinism test
    (family-specific consistency).  At least one skill must be present.
    """
    is_codex = family in _CODEX_FAMILIES
    manifest = _tarball_manifest(tgz_path)

    # Collect the skill names present in the tarball (from regular files).
    prefix = skills_prefix.rstrip("/") + "/"
    tarball_skill_names = set()
    for path in manifest:
        if not path.startswith(prefix):
            continue
        rest = path[len(prefix):]
        if "/" in rest:
            tarball_skill_names.add(rest.split("/")[0])

    test_case.assertTrue(
        tarball_skill_names,
        f"{family}: tarball has no skills under {skills_prefix}; "
        f"every plugin must ship at least one skill")

    # For each skill, verify content and modes against the working copy.
    for skill_name in sorted(tarball_skill_names):
        source_dir = work / "skills" / skill_name
        test_case.assertTrue(
            source_dir.is_dir(),
            f"{family}: tarball ships skill {skill_name!r} but "
            f"{source_dir} does not exist in the working copy")

        tarball_prefix_skill = f"{prefix}{skill_name}/"

        # Compute the expected bytes for SKILL.md and any generated
        # files for Codex families.
        generated_files = {}  # tarball_path -> expected_bytes
        if is_codex:
            skill_md_source = (source_dir / "SKILL.md").read_text()
            converted, openai_yaml = _codex_skill_convert(
                skill_name, skill_md_source)
            generated_files[f"{tarball_prefix_skill}SKILL.md"] = \
                converted.encode()
            if openai_yaml is not None:
                generated_files[
                    f"{tarball_prefix_skill}agents/openai.yaml"
                ] = openai_yaml.encode()

        # Walk the source directory and verify each regular file.
        for src_file in sorted(source_dir.rglob("*")):
            if not src_file.is_file():
                continue
            rel = src_file.relative_to(source_dir)
            tarball_path = f"{tarball_prefix_skill}{rel}"

            if tarball_path in generated_files:
                # Codex conversion replaces this file's content.
                expected_bytes = generated_files[tarball_path]
            else:
                expected_bytes = src_file.read_bytes()
            expected_hash = hashlib.sha256(expected_bytes).hexdigest()

            test_case.assertIn(
                tarball_path, manifest,
                f"{family}: skill file {tarball_path} missing "
                f"from tarball")
            actual_hash, actual_mode = manifest[tarball_path]
            test_case.assertEqual(
                actual_hash, expected_hash,
                f"{family}: {tarball_path} content differs from "
                f"expected (working copy"
                f"{' + codex conversion' if tarball_path in generated_files else ''})")
            test_case.assertEqual(
                actual_mode, "0o644",
                f"{family}: {tarball_path} mode {actual_mode} "
                f"is not 0o644")

        # Verify generated-only files (e.g. agents/openai.yaml) that
        # have no source counterpart in the working copy.
        for gen_path, expected_bytes in sorted(generated_files.items()):
            if gen_path.endswith("/SKILL.md"):
                continue  # Already checked above via source walk.
            expected_hash = hashlib.sha256(expected_bytes).hexdigest()
            test_case.assertIn(
                gen_path, manifest,
                f"{family}: generated file {gen_path} missing "
                f"from tarball (codex conversion should produce it)")
            actual_hash, actual_mode = manifest[gen_path]
            test_case.assertEqual(
                actual_hash, expected_hash,
                f"{family}: {gen_path} content differs from "
                f"independently computed codex conversion")
            test_case.assertEqual(
                actual_mode, "0o644",
                f"{family}: {gen_path} mode {actual_mode} "
                f"is not 0o644")

        # Verify no extra regular files under this skill in the tarball.
        tarball_files = {p for p in manifest
                        if p.startswith(tarball_prefix_skill)}
        source_files = set()
        for src_file in source_dir.rglob("*"):
            if src_file.is_file():
                rel = src_file.relative_to(source_dir)
                source_files.add(f"{tarball_prefix_skill}{rel}")
        # Include generated files in the expected set.
        source_files.update(generated_files)
        extra = tarball_files - source_files
        test_case.assertEqual(
            extra, set(),
            f"{family}: tarball has extra files under {skill_name}: "
            f"{sorted(extra)}")
# ---- Test classes ----
# Each Bazel target runs one class in its own process.  Mutation and
# identity tests are split into A-H groups of one family each so that
# every family is checked for every mutation while each target packs
# exactly one baseline and runs exactly one decision.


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
    working copy.  For each skill directory found in the tarball, every
    regular file's SHA-256 is compared against the corresponding source
    file in ``skills/<name>/``, and its mode is checked against ``0o644``.
    Extra files within a skill directory also fail.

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

        Verifies content hashes and modes of every regular file under
        the skills directory in the tarball against the working copy's
        ``skills/`` tree and the fixed mode constant ``0o644``.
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
                    skills_prefix)


class _MutationTestBase:
    """Base class for mutation tests.

    Each subclass sets MUTATION_INDEX and STAGE_FAMILIES.  Every
    mutation is split into A-H Bazel targets whose STAGE_FAMILIES
    are drawn from _GROUPS, ensuring every family is checked while
    each target packs exactly one baseline.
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
# Bazel can run them as independent small-test targets.  One family
# per group (A-H) keeps each target within the 60 s budget.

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

    Creates a dedicated minimal tree with the two scripts the hook needs
    (``pi-plugin-prepack.sh`` and ``plugin-skills.ts``), a single fixture
    skill, a pre-existing dist file, a bin script and the fixture
    package manifest.  No live skills are copied and no ``bun install``
    runs — ``plugin-skills.ts`` uses only Bun builtins.

    The fixture is packed through the real ``pi-plugin-prepack.sh`` and
    every regular file in the resulting archive is checked against the
    independently computed expected paths, SHA-256 digests and modes.
    Directory entries are not required (bun pm pack omits them).

    This covers mutations that fall outside the skills prefix:

      - A file planted in ``dist/`` (e.g. ``dist/extra.js``) is an
        unexpected archive member.
      - Changed bytes in any shipped file (``dist/fixture-entry.js``,
        ``bin/cipher``, skill SKILL.md) produce a SHA-256 mismatch.
      - A mode change (e.g. removing the execute bit on ``bin/cipher``)
        is a mode mismatch against the expected ``0o755``.
      - An added skill is an unexpected member under ``dist/skills/``.
    """

    @classmethod
    def setUpClass(cls):
        # Reuse the module-level tmpdir (created by _ensure_stage) or
        # create one if the fixture target runs alone.
        if _stage["tmpdir"] is None:
            _stage["tmpdir"] = tempfile.TemporaryDirectory()
            atexit.register(_stage["tmpdir"].cleanup)
        cls._tmpdir = _stage["tmpdir"].name

    def _build_fixture_and_pack(self):
        """Create the fixture tree, run the hook, pack, return the tarball
        path and the stamped package.json bytes (read before the pack).
        """
        tmpdir = self._tmpdir

        # Build a dedicated minimal tree.  The prepack script derives
        # root from BASH_SOURCE, so the directory layout must be:
        #   fixture-root/
        #     scripts/pi-plugin-prepack.sh   (copied from checkout)
        #     scripts/plugin-skills.ts       (copied from checkout)
        #     skills/<fixture>/SKILL.md      (the single fixture skill)
        #     plugins/pi-cipher-fixture/     (the fixture package)
        root = Path(tmpdir) / "fixture-root"
        if root.exists():
            shutil.rmtree(root)
        root.mkdir()

        # Copy only the two scripts the hook needs.
        scripts_dst = root / "scripts"
        scripts_dst.mkdir()
        for name in ("pi-plugin-prepack.sh", "plugin-skills.ts"):
            shutil.copy2(CHECKOUT / "scripts" / name,
                         scripts_dst / name)

        # Create the single fixture skill.
        skill_dir = root / "skills" / _FIXTURE_SKILL_NAME
        skill_dir.mkdir(parents=True)
        (skill_dir / "SKILL.md").write_text(_FIXTURE_SKILL_MD)

        # Create the fixture package.
        pkg = root / "plugins" / "pi-cipher-fixture"
        pkg.mkdir(parents=True)
        (pkg / "package.json").write_text(_FIXTURE_PACKAGE_JSON)
        (pkg / "README.md").write_text(_FIXTURE_README)
        dist_dir = pkg / "dist"
        dist_dir.mkdir()
        (dist_dir / "fixture-entry.js").write_text(_FIXTURE_ENTRY_JS)
        bin_dir = pkg / "bin"
        bin_dir.mkdir()
        bin_script = bin_dir / "cipher"
        bin_script.write_text(_FIXTURE_BIN_SCRIPT)
        bin_script.chmod(0o755)

        # Stamp the version BEFORE the hook runs so the test can
        # compute the expected digest from the stamped bytes.
        pj_path = pkg / "package.json"
        stamp = subprocess.run(
            ["jq", "--arg", "v", "0.0.1-fixture",
             '.version = $v'],
            input=pj_path.read_text(),
            capture_output=True, text=True, check=True)
        pj_path.write_text(stamp.stdout)
        stamped_pj_bytes = pj_path.read_bytes()

        # Pack (runs the prepack hook, then creates the tarball).
        dest = Path(tmpdir) / "fixture-tarballs"
        dest.mkdir(exist_ok=True)
        for old in dest.glob("*.tgz"):
            old.unlink()

        result = subprocess.run(
            ["bun", "pm", "pack", "--destination", str(dest)],
            capture_output=True, text=True,
            cwd=str(pkg), timeout=120)
        self.assertEqual(
            result.returncode, 0,
            f"fixture pack failed: {result.stderr}")

        tarballs = list(dest.glob("*.tgz"))
        self.assertEqual(len(tarballs), 1,
                         f"expected 1 tarball, got {len(tarballs)}")
        return tarballs[0], stamped_pj_bytes

    def _expected_manifest(self, stamped_pj_bytes):
        """Return the expected ``{path: (sha256_hex, mode_octal)}`` dict.

        Only regular files — no directory entries.  The SHA-256 of each
        file is computed from the fixture constants defined at the top
        of this module; ``stamped_pj_bytes`` is the package.json content
        AFTER the jq version stamp, captured before any hook ran.
        """
        def _h(text_or_bytes):
            if isinstance(text_or_bytes, str):
                text_or_bytes = text_or_bytes.encode()
            return hashlib.sha256(text_or_bytes).hexdigest()

        return {
            "package/package.json":
                (_h(stamped_pj_bytes), "0o644"),
            "package/README.md":
                (_h(_FIXTURE_README), "0o644"),
            "package/bin/cipher":
                (_h(_FIXTURE_BIN_SCRIPT), "0o755"),
            "package/dist/fixture-entry.js":
                (_h(_FIXTURE_ENTRY_JS), "0o644"),
            f"package/dist/skills/{_FIXTURE_SKILL_NAME}/SKILL.md":
                (_h(_FIXTURE_SKILL_MD), "0o644"),
        }

    def test_hook_fixture_complete_archive(self):
        """The complete archive of a controlled fixture matches the
        independently computed expected manifest.

        Every regular file's path, SHA-256 digest and mode is checked.
        No prefix filtering: a file planted anywhere in the archive by
        a hook change fails.
        """
        tgz_path, stamped_pj_bytes = self._build_fixture_and_pack()
        actual = _tarball_manifest(tgz_path)
        expected = self._expected_manifest(stamped_pj_bytes)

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
            f"fixture archive is missing expected members: "
            f"{sorted(missing)}")

        # 3. Every member's digest and mode match.
        for path in sorted(expected):
            exp_hash, exp_mode = expected[path]
            act_hash, act_mode = actual[path]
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
        _copy_tree(work, cls._installed)
        _install_dependencies(cls._installed)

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
        # Pick pi_envoy -- it has a prebuild.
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
        _copy_tree(work, source_only)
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
        _decision_phases(result.stderr)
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
        test_group = _CONTROL_PAIR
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
        test_group = _CONTROL_PAIR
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
                "expected no control-pair baselines after clearing")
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
