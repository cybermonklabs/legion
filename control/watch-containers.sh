#!/usr/bin/env bash
# Keeps each container the daemon at DOCKER_HOST creates or starts while this runs: the event in
# <dir>/events.txt and `docker inspect` of the container in <dir>/<id>.<create|start>.json, taken
# at once, since a test removes its containers when it ends. A create's inspect holds the port
# bindings the container asked for; a start's holds the ports Docker published.
# Usage: setsid watch-containers.sh <dir>; the caller ends it by signalling its process group.
set -uo pipefail

dir=${1:?usage: watch-containers.sh <dir>}
mkdir -p "$dir"
docker events --filter type=container --filter event=create --filter event=start \
  --format '{{.TimeNano}} {{.Action}} {{.Actor.ID}} {{index .Actor.Attributes "name"}}' |
  while read -r time action id name; do
    echo "$time $action $id $name" >> "$dir/events.txt"
    docker inspect "$id" > "$dir/$id.$action.json" 2>> "$dir/inspect-errors.txt" || true
  done
