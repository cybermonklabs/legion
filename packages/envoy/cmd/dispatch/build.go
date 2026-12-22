package main

// buildCommit is the legion commit this binary was built from. Only the image build stamps it
// (packages/envoy/docker/Dockerfile passes its LEGION_COMMIT build argument through -ldflags -X,
// and refuses anything but a full commit sha); every other build leaves it empty, and /healthz
// then reports the commit as null rather than naming one it cannot vouch for.
var buildCommit string
