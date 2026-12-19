#!/bin/sh
# Playwright's WebKit build launches on the image: the WebKit of the playwright-core the Playwright
# packages/dispatch locks hold, so a Playwright whose WebKit needs a library the image's packages
# lack fails here. First, the revisions the server playwright serves are those browsers.json of
# that playwright-core names, so the download below is the one Playwright asks for. Then, as the
# runtime user, with HOME, TMPDIR and PLAYWRIGHT_BROWSERS_PATH in scratch, `cli.js install webkit`
# downloads WebKit and its ffmpeg from that server (PLAYWRIGHT_DOWNLOAD_HOST), and webkit-launch.mjs
# launches it once, headless, through Playwright's own host validation and prints its one line,
# `webkit: Playwright <version> launched WebKit <version>`, which must start so.
    set -eu; \
    served="$(cd /probe/servers/playwright/builds && find . -mindepth 2 -maxdepth 2 -type d | sed 's|^\./||' | LC_ALL=C sort)"; \
    named="$(node -e 'for (const b of require(process.argv[1]).browsers) if (b.name === "webkit" || b.name === "ffmpeg") console.log(b.name + "/" + b.revision)' /probe/files/playwright-core/browsers.json | LC_ALL=C sort)"; \
    echo "webkit: the server playwright serves $(echo $served), and browsers.json names $(echo $named)"; \
    test "$served" = "$named"; \
    scratch="$(mktemp -d)"; \
    export HOME="$scratch" TMPDIR="$scratch" PLAYWRIGHT_BROWSERS_PATH="$scratch/browsers" PLAYWRIGHT_DOWNLOAD_HOST="http://127.0.0.1:$PROBE_SERVER_PLAYWRIGHT"; \
    /opt/node/bin/node /probe/files/playwright-core/cli.js install webkit; \
    /opt/node/bin/node /probe/files/webkit-launch.mjs /probe/files/playwright-core > "$scratch/webkit-check"; \
    cat "$scratch/webkit-check"; \
    case "$(cat "$scratch/webkit-check")" in \
      "webkit: Playwright "*) ;; \
      *) echo "webkit-launch.mjs's line does not start with 'webkit: Playwright '" >&2; exit 1 ;; \
    esac; \
    rm -rf "$scratch"
