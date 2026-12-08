#!/usr/bin/env bash
set -euo pipefail
python3 -B -m unittest -v bazel.repository_inputs_test
python3 -B bazel/repository_inputs.py
