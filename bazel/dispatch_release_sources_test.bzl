"""Unit tests of release_sources, which picks each release's commit and whether the lock holds its Go modules."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load(":dispatch_release_sources.bzl", "release_sources")

_PREVIOUS = "854c264ee3aa8477c7c4077acd9e76796c06094d"
_BASE = "62110c253b58ea2c852b60b85a7cd371f4951eac"
_EXPLICIT = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
_OUTSIDE = "5d31354332e46caf706d01c6787d93132781d175"

_RELEASES = [
    struct(name = "previous", pin = "PREVIOUS_RELEASE_COMMIT", commit = "", include_pi_shared = False),
    struct(name = "base", pin = "BASE_COMMIT", commit = "", include_pi_shared = False),
    struct(name = "explicit", pin = "", commit = _EXPLICIT, include_pi_shared = True),
]

_CHECKED_IN = {"BASE_COMMIT": _BASE, "PREVIOUS_RELEASE_COMMIT": _PREVIOUS}

_LOCKED = {_BASE: True, _EXPLICIT: True, _PREVIOUS: True}

def _plan(pins, checked_in = _CHECKED_IN, building_archives = False):
    sources, covered = release_sources(_RELEASES, pins, checked_in, _LOCKED, building_archives)
    return [(source.name, source.commit, source.include_pi_shared, source.locked) for source in sources], covered

def _release_sources_test_impl(ctx):
    env = unittest.begin(ctx)
    lock = sorted(_LOCKED.keys())
    asserts.equals(
        env,
        ([("previous", _PREVIOUS, False, True), ("base", _BASE, False, True), ("explicit", _EXPLICIT, True, True)], lock),
        _plan(_CHECKED_IN),
        "the checked-in pins",
    )
    asserts.equals(
        env,
        ([("previous", _PREVIOUS, False, False), ("base", _BASE, False, False), ("explicit", _EXPLICIT, True, False)], lock),
        _plan(_CHECKED_IN, building_archives = True),
        "each published archive carries its own proxy, including releases in the lock",
    )
    asserts.equals(
        env,
        ([("previous", _OUTSIDE, False, False), ("base", _BASE, False, True), ("explicit", _EXPLICIT, True, True)], lock),
        _plan(dict(_CHECKED_IN, PREVIOUS_RELEASE_COMMIT = _OUTSIDE)),
        "TWO_BUILDS_PREVIOUS at a commit the lock does not cover",
    )
    asserts.equals(
        env,
        ([("previous", _BASE, False, True), ("base", _BASE, False, True), ("explicit", _EXPLICIT, True, True)], lock),
        _plan(dict(_CHECKED_IN, PREVIOUS_RELEASE_COMMIT = _BASE)),
        "TWO_BUILDS_PREVIOUS at a commit the lock covers",
    )
    moved = dict(_CHECKED_IN, PREVIOUS_RELEASE_COMMIT = _OUTSIDE)
    asserts.equals(
        env,
        sorted([_BASE, _EXPLICIT, _OUTSIDE]),
        _plan(moved, moved)[1],
        "a checked-in pin moved to a commit the lock does not cover",
    )
    return unittest.end(env)

release_sources_test = unittest.make(_release_sources_test_impl)
