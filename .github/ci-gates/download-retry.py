# The jobs that prove the retry rather than the build (dispatch://INFRA-1545, T7):
# download-retry runs each real site under .github/scripts/ci-fault-proxy.py, and
# download-retry-images, download-retry-images-apk and download-retry-images-worker build the four
# Dockerfiles under the same fault (the Envoy, held-port, `browser` and `browser-apt` runs in the
# first, the Envoy and held-port alpinelinux.org runs as the legs of the second's matrix, and the
# worker image once for each leg of the third's matrix), all three on the download_retry_images
# input, which the gate below names through the first of them; its reads are all three jobs'.
# Each gate declares the machinery alone — the retry loop, the fault, the rig, and the composite
# actions or Dockerfiles whose own downloads run under it — and nothing those downloads read. A
# manifest, a lockfile, a pin or a module file moves the bytes that come down the wire; what
# these jobs prove is that a download survives a faulting host, which those bytes cannot
# change. So this gate declares none of them, and the filter beside it names none either:
# between them the bun install set, the Go workspace and the two tool pins made an ordinary
# dependency bump select a job of about two hours. The job that proves a version is the one
# that builds with it — worker-image, browser-image and envoy-smoke for the images, every Bun
# and Go job for the rest.
GATE = gate("download_retry", RETRY_JOB, reads=RETRY_SITE_READS + RETRY_IMAGE_READS)
