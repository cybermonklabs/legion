---
title: Envoy
parent: legion
paths: [packages/envoy]
---
Under Bazel, a Go test owns its PostgreSQL service from the checksum-pinned archives in `bazel/postgres`.
The measured pilot record can instead keep that exact target on a job service through `bazel/go/services-kept.txt`.
A test may own a different service through `services` while retaining Postgres through `job_services = ["postgres"]`.
Its logical wrapper label stays in `services-kept.txt`, and that wrapper omits `block-network` so it can reach the retained server.
It cannot declare the same service in both lists.
A target tagged `no-test-services` cannot retain a service.

Its NATS servers run in the test process, including other releases built by the version harnesses.
The four `infra/gcp` cluster tests instead start pinned child programs from runfiles.
An approved image-subject exception in `bazel/go/services-r10-exceptions.txt` keeps its real image and Docker route.
It takes no job service URL.
Retained job services and the outside-Bazel `testpg.URL` fallback use the image pins, not the target archives.
`bazel/services-inventory.sh` checks these routes against the real graph in lint.
