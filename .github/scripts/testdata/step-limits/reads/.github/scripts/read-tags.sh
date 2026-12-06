#!/usr/bin/env bash
set -euo pipefail
gh_read git -C "$1" ls-remote origin 'refs/tags/v*'
