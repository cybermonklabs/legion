#!/usr/bin/env bash
set -euo pipefail

exec 3<>"/dev/tcp/127.0.0.1/${1:?Keeper client port}"
printf ruok >&3
read -r -n 4 -t 1 response <&3
[[ $response == imok ]]
