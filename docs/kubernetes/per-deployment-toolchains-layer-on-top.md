# Per-deployment toolchains layer on top

The base image carries Legion's own tools and the generic toolchain listed in [Worker image](worker-image.md#worker-image), and nothing in it is specific to one repository, so a Go, Python or Node repository runs on the published image as it is.
A deployment whose repositories need more than that (a system library, another language, a different Node or Go line) builds its own image in **its** repo:

```dockerfile
FROM ghcr.io/cybermonklabs/legion-worker@sha256:…
# deployment toolchain here
```

and pins `runtime.kubernetes.image` to *that* image's digest.
The derived image's build runs `legion probe-image` as its last step, with the flags of the published image's build (`--plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --skip-agent-models`, and `--claude-root` and `--claude-code-pin` at their defaults, the image's own paths) and with no `LEGION_IMAGE_PROBE_RUN`.
That run makes the `pi.agents` probe, the session-storage probe and the Claude lane on the derived image's final filesystem, and it fails the build when one of them fails.
The daemon's boot run does not make those three probes ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)), so nothing at boot makes them on what the derived layer changed, for example a layer that replaces `/opt/omp` or `/opt/legion`.
The runtime sets every container's `PATH` itself (the image's `PATH` with its own directories in front), so an `ENV PATH` in the derived image never reaches a pod:
put the added commands in `/usr/local/bin` or `/usr/bin`, and outside `HOME`, where a pod's volumes would shadow them.
Oh My Pi's Python tool also starts its kernel with an allowlisted environment (`PATH`, `HOME`, `USER`, `TMPDIR`, the `LC_`, `XDG_` and `PI_` prefixes and a few more), so any other `ENV` of the derived image (a toolchain home such as `ELAN_HOME`, a cache directory) is missing there and in everything it spawns, while the bash tool keeps it:
when a command needs such a variable, install it as a wrapper in `/usr/local/bin` that sets the variable when it is unset.
What the deployment adds churns on its own schedule, not Legion's release schedule, and the deployment's repo owns its reproducibility.

From dispatch://INFRA-3257 on, the base image carries the Google Cloud SDK's `gcloud` and `bq` and azure-cli's `az`, so a deployment layer that installed them for its repositories no longer needs to.
From dispatch://INFRA-5857 on, it also carries `gke-gcloud-auth-plugin`.
A layer that still installs them collides with the base's:
an SDK unpacked at `/opt/google-cloud-sdk` writes over the base's tree, and a `gcloud`, `bq`, `gke-gcloud-auth-plugin` or `az` linked into `/usr/local/bin` meets the base's link of that name, where `ln -s` without `-f` fails the build and a forced link or a copy replaces the base's program.
A `COPY` to that full name writes through the link into the SDK's own file: a layer that puts a script of its own there removes the link first.
A stock SDK trusts the CA files it ships, which hold the compromised emSign and AAA roots: measured on 2026-11-18, gcloud 589.0.0 and bq 2.1.40 accepted the emSign chain ([Worker image](worker-image.md#worker-image)), so the layer's program would trust what the base's refuses.
Drop such a step.
A deployment that needs its own copy of the SDK first removes the base's tree (`rm -rf /opt/google-cloud-sdk`), then installs its copy at that path with `core/custom_ca_certs_file` set to Debian's bundle, as `packages/daemon/docker/worker.Dockerfile` does, so the base's links in `/usr/local/bin` run that copy.
An `az` of its own takes the base's place the same way: remove `/opt/azure-cli` first, then install the copy there behind a wrapper at `/opt/azure-cli/bin/az` that sets `REQUESTS_CA_BUNDLE` to that bundle, as the base's wrapper does.
