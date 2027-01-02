"""RecordInside Job only (INFRA-9656): Go tests whose record is made in their test action.

Each Go test in RECORDED gets a second public test, <name>_recorded (with shards <name>_recorded_shard_<n>),
that runs the same inner built by go_recorded_binary (@incremental//bazel/go:record.bzl) and leaves the
record in its undeclared outputs under record/. The test itself keeps its action and its key.
In the recorded configuration every library and test of the envoy module compiles gotests' copies of its
files. RECORDED.bzl is written by the Job.
"""

load("//bazel/recorded:targets.bzl", _RECORDED = "RECORDED")

RECORDED = _RECORDED
RECORD_ON = "@incremental//bazel/go:record_on"
LEGIONRAN = "@incremental//gotests/flags/legionran"
RAN = "github.com/sjawhar/envoy/legionran"
INBAZEL = "@incremental//bazel/go:inbazel"
_MODULE = "packages/envoy"
_MODULE_PATH = "github.com/sjawhar/envoy"

def recordable_importpath(package):
    """The import path of a package of the envoy module, or None for a package elsewhere."""
    if package == _MODULE:
        return _MODULE_PATH
    if package.startswith(_MODULE + "/") and not package.startswith(_MODULE + "/infra"):
        return _MODULE_PATH + package[len(_MODULE):]
    return None
