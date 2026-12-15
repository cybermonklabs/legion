#!/usr/bin/env bash
# A planted fault: this test must fail wherever it runs.
echo "planted failure on $(hostname), uid $(id -u), $(uname -m)"
exit 1
