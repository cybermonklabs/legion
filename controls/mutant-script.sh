#!/usr/bin/env bash
# mutant-script.sh: runs the listener's patch through airlock-mutants.sh as the script stands, and with
# cmd/cipherd added to its packages. It changes only the tree that it runs in.
here=$(cd "$(dirname "$0")" && pwd)
envoy=$here/../packages/envoy
name=nats-session-path-listener-not-wired
mkdir -p "$envoy/cmd/cipherd/testdata/mutants"
cp "$here/$name.patch" "$envoy/cmd/cipherd/testdata/mutants/"
echo "=== the script as it stands"
bash "$envoy/scripts/airlock-mutants.sh" "$name" 2>&1 | tail -5
echo "=== with cmd/cipherd in NATS_MUTANT_PACKAGES"
awk '{ print } $0 == "NATS_MUTANT_PACKAGES=(" { print "\tcmd/cipherd" }' "$envoy/scripts/airlock-mutants.sh" >"$envoy/scripts/airlock-mutants-with-cipherd.sh"
bash "$envoy/scripts/airlock-mutants-with-cipherd.sh" "$name" 2>&1 | tail -12
