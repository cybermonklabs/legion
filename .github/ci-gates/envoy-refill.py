# The envoy_refill filter's gate: what job envoy-refill reads. The refill live proof,
# e2e-refill.sh, builds refillrig, the listener and natsd, each on a line of its own, and drives
# them on a NATS server of its own. It sources lib/nats-host.sh, whose claim_nats_host builds
# internal/testnats/cmd/loopbackhost on a line of that library and claims with it the loopback
# address the server listens on. It reads no other file of the tree.
GATE = gate("envoy_refill", "envoy-refill", runs=[
    script_run(f"{ENVOY}/scripts/e2e-refill.sh", 'go build -o "$rig" ./internal/testnats/cmd/refillrig',
               f"run by {at('envoy-refill', 'Refill live proof')}", ENVOY, ["./internal/testnats/cmd/refillrig"], mode="build"),
    script_run(f"{ENVOY}/scripts/e2e-refill.sh", 'go build -o "${bin_dir}/listener" ./cmd/listener',
               f"run by {at('envoy-refill', 'Refill live proof')}", ENVOY, ["./cmd/listener"], mode="build"),
    script_run(f"{ENVOY}/scripts/e2e-refill.sh", 'go build -o "${bin_dir}/natsd" ./internal/testnats/cmd/natsd',
               f"run by {at('envoy-refill', 'Refill live proof')}", ENVOY, ["./internal/testnats/cmd/natsd"], mode="build"),
    script_run(f"{ENVOY}/scripts/lib/nats-host.sh",
               'go -C "$_nats_host_envoy" build -o "$nats_host_bin" ./internal/testnats/cmd/loopbackhost || {',
               "`packages/envoy/scripts/lib/nats-host.sh#claim_nats_host`, which e2e-refill.sh calls once per run, "
               f"run by {at('envoy-refill', 'Refill live proof')}", ENVOY, ["./internal/testnats/cmd/loopbackhost"], mode="build"),
], reads=reads(
    (f"{ENVOY}/scripts/e2e-refill.sh", at("envoy-refill", "Refill live proof")),
    (f"{ENVOY}/scripts/lib/nats-host.sh", "`packages/envoy/scripts/e2e-refill.sh#${script_dir}/lib/nats-host.sh` sources it, and "
                                          "`packages/envoy/scripts/e2e-refill.sh#claim_nats_host` claims NATS's address with it"),
) + setup_go("envoy-refill", f"{ENVOY}/go.mod"))
