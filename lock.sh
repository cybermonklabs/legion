#!/bin/bash
exec flock -o /legion/scratch/tmp/ow/build.lock "$@"
