# Entrypoint

The image's `ENTRYPOINT` is `["legion"]`, so `docker run --rm <image> version` and `docker run --rm <image> probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --skip-agent-models` work.
A pod never relies on it — the Kubernetes runtime sets every container's `command` explicitly (see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
To run anything else in the image, override it: `docker run --rm --entrypoint sh <image> -c '…'`.
