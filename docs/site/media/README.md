# Docs media

The scripts here make the site's screenshots and narrated videos from code, so each one can be
taken again when the product changes. Screenshots are not committed: `bazel test //docs/site:build`
takes them for the site build. Videos are committed with everything needed to record them again.

## Before you run anything

From the repository root:

```bash
bun install
(cd packages/dispatch && bun run build:web && bunx playwright install chromium)
```

The first command installs the workspace, the second builds the dashboard the harness serves and
the browser it is captured in. You also need Go, Python 3, `psql`, and a Postgres server named by
`LEGION_TEST_PG_DSN`, on which the run's login may create and drop databases.
Each run makes a database of its own there, boots Dispatch on it, and drops it, with the database
the harness's fake broker made beside it, when the run ends; it reads no `DATABASE_URL`.
The harness starts the e2e suite's harness through `packages/dispatch/e2e/harness-start.ts`, on
ports the OS chooses, so it never collides with an e2e run or another docs run; `DISPATCH_E2E_PORT`,
`FAKE_ENVOY_PORT`, `FAKE_GITHUB_PORT`, `FAKE_BROKER_PORT` and `PLAIN_HTTP_PORT` pin one, and an
occupied pinned port fails with `address already in use`. Its processes' output goes to
`.work/harness/<name>.log`. Every
row it writes is example data; nothing here reaches a real Dispatch, Envoy, GitHub or secrets
broker.

## Screenshots

```bash
LEGION_TEST_PG_DSN=postgres://<user>:<password>@<host>:<port>/<database> bun run docs:media
```

`bun run docs:media` runs `shots.ts`, which takes every shot. `--only inbox,board` takes the named
shots and `--set legion` one set. A set writes `docs/site/public/media/<set>/<id>.png`, and a page
embeds it with the site's base path:

```markdown
![The Dispatch Inbox: asks waiting on you, the blocking one first.](/legion/media/dispatch/inbox.png)
```

Use the shot's `alt` from the config, so the page and the image agree on what it shows.

## Narrated walkthroughs

A walkthrough is a file in `walkthroughs/` listing sections. Each section is recorded on its own,
so a weak one is re-recorded without touching the rest. Rebuild a video with:

```bash
LEGION_TEST_PG_DSN=<server> ELEVENLABS_API_KEY=<key> bun docs/site/media/walkthrough.ts answer-an-ask
```

The walkthroughs so far are `answer-an-ask`, `broadcast-and-replies`, `legion-issue-journey`, and
two made only of casts, `legion-state` and `legion-controller`. A build writes
`docs/site/public/media/videos/<name>.mp4`, captions in `<name>.vtt` from the narration, and a
poster frame in `<name>.jpg`: the video's first frame, or its last when the walkthrough sets
`poster: "last"`, as a cast that opens on an empty prompt does. Commit all three with the
walkthrough file.

Iterate on the footage without narrating it, and read the measured clip lengths it prints:

```bash
bun docs/site/media/walkthrough.ts <name> --only <section> --record-only
```

It prints each clip's length, with the action's and the recording's wall-clock seconds, and the
moment each cue landed. `--only` re-records the named sections and reuses the others' last
recordings from `.work/`; every section's action still runs, in order, so each finds the state the
ones before it left. The first build of a walkthrough records every section.

### Terminal casts

Record each section on its own (`asciinema rec --cols 100 --rows 28 <file>.cast`) and commit the
`.cast` in `walkthroughs/<name>/`, beside its walkthrough file. The pipeline draws it with
[agg](https://github.com/asciinema/agg) (`cargo install --git https://github.com/asciinema/agg`;
the crate named `agg` is a different program), at the recording's own pace with no held last
frame, keeps `window` (seconds of the drawn recording, all of it when omitted), letterboxes it to
the video's frame and narrates it like any other section. An erroring command on screen is a
re-recording, not a trim. A walkthrough made only of casts needs no harness and no `seed`.

The Legion casts run against a live daemon: `walkthroughs/legion-operator/record-casts.sh` builds
one on example data, with scratch PostgreSQL, NATS, and Envoy, and records both
from it into that directory, `state.cast` first and then `controller.cast`, whose controller
registers with the daemon the first one read. `legion-state` and `legion-controller` render them.
It needs Go, Docker, `jq`, curl, tmux, Bun, mise, jj, python3 and asciinema, and checks for each
before it starts.

### Before you commit a video

Watch it, then read it. Make a contact sheet, a frame every 2.5 seconds
(`ffmpeg -i <video> -vf "fps=1/2.5,scale=640:-1,tile=3x5" -frames:v 1 sheet.png`), and again at
`scale=512:-1` for how it reads at half size; look densely at every section boundary. Crop small
text (sidebar labels, form fields, terminal chrome) at native size before reading it. Check that
no error shows anywhere on screen, that every caption line matches the frames it plays over, and
that nothing private is on screen.
