#!/bin/sh
# Every downloaded binary runs on this base, and git is new enough for jj. mise answers --version
# with MISE_CACHE_DIR and MISE_DATA_DIR in scratch, where its version check's cache and its
# migrations marker go. jj's git backend must accept the image's git: `jj git clone` of a scratch
# bare repository runs jj's `git fetch --porcelain` subprocess as `legion workspace-init` does in
# the init container, with no network; a git older than 2.42 fails it (`Git does not recognize
# required option: porcelain`), which `legion probe-image` alone would never show, since it runs
# no jj. The pinned omp must list --session-id in its help, a floor on the pin.
# These are the real binaries, as the image ran this check before its wrappers were in
# /opt/legion/bin: 60-final.sh holds the wrappers, and the CodeGraph plugin's link, which layer 15
# makes, to their paths.
PATH=${PATH#/opt/legion/bin:}
    set -eu; \
    bun --version; omp --version; omp --help | grep -q -e '--session-id'; jj --version; gh --version; git --version; codegraph --version; \
    scratch="$(mktemp -d)"; \
    MISE_CACHE_DIR="$scratch/mise-cache" MISE_DATA_DIR="$scratch/mise-data" mise --version; \
    git init --quiet --bare "$scratch/origin.git"; \
    jj git clone "$scratch/origin.git" "$scratch/clone"; \
    rm -rf "$scratch"
