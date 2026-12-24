"""The -filer.collection of //bazel/seaweedfs:server, the collection its filer writes its own files
into, the one place it is written.

The itest_service gives it to weed_server.sh (FILER_COLLECTION), which starts the server with it,
and bazel/go/services.bzl's seaweedfs service gives it to the test (TESTS3_FILER_COLLECTION), whose
one-collection.sh grows it before anything is written. A test that grew another name would still
pass prepare's check, which counts the collections, and the filer's own log, written about a
minute after its first entry, would then grow this collection under the test.
"""

FILER_COLLECTION = "tests3"
