# Rewrite with instructions demo

A live demo of Rewrite with a person's own instructions on the ask card (dispatch://INFRA-8756):
the Dispatch web app, run by Vite, with a stubbed back end in the browser. It is a prototype for
the owner's agreement, not part of the browser suite, and not for merge.

Every word of the asks and the rewrites is invented. They are in the repository, and a
note in the bottom right corner of every page says that the back end is stubbed and the text
invented.

## What it shows

- The card's menu holds **Rewrite with instructions…** (`Shift+R`, drawn `⇧R`) right after
  Rewrite (`r`). An approval request's menu holds neither.
- The item opens a box above the question, with the focus in its field and three ready choices:
  **Shorter**, **Plainer** and **More detail**. Enter sends what the field holds, Shift+Enter adds
  a line, and a ready choice sends at once. Escape, or the focus leaving the box, closes it and
  keeps what it holds. Enter on an empty field says "Type an instruction or pick a choice". Past
  1,800 characters the box shows its count, and past 2,000 Enter says "Instructions hold at most
  2,000 characters".
- After a send the box closes, the badge reads **Rewriting…**, and the rewrite's words show in
  place of the question as they come. The badge then reads **Rewritten**, which shows the agent's
  wording when pressed (`w`).
- An instruction to change an option's label streams a rewrite, and then the card goes back to the
  agent's wording with **Rewrite failed**. Its tooltip names the rule ("A rewrite keeps each
  option's label."), what the rewrite changed, and "Change the instructions (Shift+R)". A press on
  the badge opens the box with those instructions selected.

The asks to try it on (project PANE, signed in as `alice`), each by its id in
`web/src/demo/seed.ts`, opened with `/?item=<ask id>`:

- PANE-5 "Go with B per the train for the R3 flip audit?": every kind of instruction below.
- PANE-2 "Ship `--dry-run` as is?": a short first line, a link and a `Ref:` line, which a
  rewrite keeps, also in French.
- PANE-3 "Which service moves first?": Rewrite, Shorter.
- PANE-1: an approval request, which is not rewritten.

## What the stub follows

The stub cannot follow an instruction; it picks one of the seed's rewrites by the words it
finds (`instructionKind` in `web/src/demo/server.ts`):

| Words in the instruction | Rewrite |
| --- | --- |
| label, rename, change the options | streams, then fails with the label rule |
| French | the question and descriptions in French, labels kept |
| keep | keeps "flip audit" and "the train" (PANE-5) |
| short, brief, concise | shorter |
| plain, simple, jargon, easier | plainer words |
| detail, context, explain, more | more detail |
| anything else, or none (`r`) | the rewrite with no instructions |

An ask with no fixture for a kind gets its rewrite with no instructions.

## Files

- `web/vite.demo.config.ts`: Dispatch's Vite config with the stub put into the page before the
  app's entry (`web/src/demo/install.ts`), so no app file imports demo code. The dev server
  proxies nothing.
- `web/src/demo/`: the stub. `install.ts` replaces `fetch` and `WebSocket` and records any request
  no route answers in `window.__dispatchDemoUnanswered`; `clock.ts` fixes the page's clock at the
  seed's moment; `seed.ts` holds the project, the asks and their rewrites; `server.ts`
  answers the routes; `live.ts` is `/ws/live`; `banner.ts` is the corner note; `file-router.ts` is
  the single file's router.
- `e2e/rewrite-instructions-demo/single-file.ts` builds the single file.

Writes change the stub's state, which the tab keeps in sessionStorage across a reload; a new tab
starts from the seed again.

## Run the demo

```sh
bun install
cd packages/dispatch/web
bunx vite --config vite.demo.config.ts --port 5191 --host 127.0.0.1
```

Open `http://127.0.0.1:5191/?item=a5000000-0000-4000-8000-000000000005`.

## Build the single file

```sh
cd packages/dispatch
bun e2e/rewrite-instructions-demo/single-file.ts --out "$TMPDIR/rewrite-instructions-demo.html"
```

It makes one Vite build (`DISPATCH_DEMO_SINGLE_FILE=1`: one script with every asset inlined) and
writes the script, the stylesheet and the icon into the page, which then opens from the disk in
Chrome with no network. The router reads the address's fragment (`#/?item=<ask id>`).

## What the stub does differently from the server the design describes

- The rewrite's words are the seed's own, not a model's, and the instruction picks among them
  as the table above says.
- The running rewrite's words come in the ask's read (`rewrite.draft`), which the live socket
  refreshes. The server streams them on a route of their own (INFRA-3231's slice S2a), and the
  read carries no such field.
- No side question goes to the asking agent, and no refine follows.
