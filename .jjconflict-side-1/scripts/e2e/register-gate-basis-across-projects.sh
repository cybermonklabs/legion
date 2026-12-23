#!/usr/bin/env bash


set -euo pipefail

export REGISTER_GATE_BASIS_ACROSS_PROJECTS=1 REGISTER_GATE_BASIS_LINK=route
exec bash "$(dirname "$0")/register-gate-basis.sh"
