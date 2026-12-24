#!/usr/bin/env bash
# Keeps each container the daemon at DOCKER_HOST creates or starts while this runs: the event, with
# the container's name and image, in <dir>/events.txt and `docker inspect` of the container in
# <dir>/<id>.<create|start>.json, taken at once, since a test removes its containers when it ends.
# A create's inspect holds the port bindings the container asked for; a start's holds the ports
# Docker published. The event's image outlives a container that Docker removes as soon as its start
# fails, as it does one created with AutoRemove (Testcontainers' reaper), whose inspect can be empty.
# Usage: setsid watch-containers.sh <dir>; the caller ends it by signalling its process group.
set -uo pipefail

dir=${1:?usage: watch-containers.sh <dir>}
mkdir -p "$dir"
docker events --filter type=container --filter event=create --filter event=start \
  --format '{{.TimeNano}} {{.Action}} {{.Actor.ID}} {{index .Actor.Attributes "name"}} {{index .Actor.Attributes "image"}}' |
  while read -r time action id name image; do
    echo "$time $action $id $name $image" >> "$dir/events.txt"
    docker inspect "$id" > "$dir/$id.$action.json" 2>> "$dir/inspect-errors.txt" || true
  done
