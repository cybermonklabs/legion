#!/usr/bin/env bash
set -euo pipefail

exec bash "$(cd "$(dirname "$0")" && pwd)/issue-pod-start-kind.sh" --small
