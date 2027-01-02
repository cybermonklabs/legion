# Moving the tests off the old comment and message routes: where it stands

**What it is.** Many tests use an old comment or message route only to set something up. The tool `tools/routecalls` moves those requests onto helpers of `apitest`, so that the pull requests that delete the routes stay small. **This work has ended.** INFRA-10590 lets the test server keep the old routes, so nobody has to move these tests for a deletion any more. This note is for whoever wants the tool or piece 1.

**Where it is.** The tool and every script are on the checkpoint branch. The tool is in `tools/routecalls`, its input is `packages/envoy/routecalls.json`, and the scripts are in `checkpoint/call-mover`. The branch stands on commit a953aebcdf61 of `scratch/infra-10465-routecalls`.

**Done**
- The tool leaves no file out any more. Its recorder also writes down each refusal with status and code, and `compare.py` shows a changed one. A request over a real connection shows the status of a refusal only.
- The four earlier pieces, made on main 261a73d57466, are replaced. Nobody needs them.

**What each run proved**
- The making script, on #11493's head cf9eb48e0109: 416 requests in 199 files move, and `gofmt` and `vet` are clean. This was a trial. Its pieces are not for a pull request.
- The green run of the trial's piece 1, on the same head: the tool gives the piece again (41 of 41 requests), and all 145 tests of `tests/inbox` pass. So that script works. Pieces 2 to 5 had no such run.
- The comparisons of the earlier pieces 3 and 4, on main 261a73d57466. None of them counts for a new piece.
  - Green: the graph tests, and a few chosen tests in nine folders. In the graph tests five differ between two runs before the move too, and the move does not reach them. The comparison was red each time it had to be, for another body and for a write sent twice.
  - Red: artifacts, issues and writes. Most lines that I read differ only in a value made anew in each run, such as a signed token. `compare.py` hides the signed tokens and session signatures now, but these folders have not been compared again. So whether the move is clean there is open.
  - Stopped before its end: the conversations tests and two more runs.
- One test folder with the new recorder: it wrote down 324 refusals, each with its code. `TestAHeldReportOfAnUnknownValueIsRefused` failed once there on a busy machine. It passed twice alone with the recorder and twice without it.
- The comparison of the trial's piece 1, on the same head: the 145 inbox tests sent the same 7,678 requests before and after, apart from tests that poll, and had the same results. It was red for each of the three controls: another body, a write sent twice, and a changed refusal code. So no request of piece 1 changed, and the new control works on a real server.
- Not run: the comparison, and the tests, of pieces 2 to 5.

**The five pieces.** Piece 1 stands on `main`. Pieces 2 to 5 each stand on piece 1 alone, so they can open together once it is merged. `eight/cut.txt` names the folders.
1. inbox, and the four new helpers (trial: 17 files)
2. access, sight, documents, asks, rest (57)
3. routes, requests, artifacts, issues, closes, writes, projects, and the fixtures (62)
4. search, graph, checks, issue state, issue lists (40)
5. conversations, delivery, roundtrips, legion, workflow, plain (27)

**How to go on, if somebody wants to.** Check the checkpoint branch out as a worktree and name it in `MOVER_WORKTREE`. Copy `checkpoint/call-mover` to a folder outside it, and put `go.sh` and `sh.sh` from `run` into `$TMPDIR/remote`. Then, in `eight`:
1. `bash tool.sh && bash make.sh`, then `go.sh mover30-make <main> 8 32Gi 96Gi`. The runner makes all pieces. It has to end with `END, fail=0`.
2. `bash take.sh <its log>` makes the same trees here, without a checkout. It writes the runner scripts, the message files and the texts.
3. Run `mover30-1` to `mover30-5` on the same `main`. Each proves `same-files`, `gofmt`, `vet` and the tests of its own folders. Each has to end with `END, fail=0` before its piece opens.
4. The caller runs `bash commit.sh`. It makes the commits from the trees and message files, and puts their hashes into the texts. After a later run, `texts.py <piece>=<commit>... tool=<commit>` writes the texts again with its numbers.
5. Run the comparisons `mover30-c*` beside `ci`. `TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7` will probably be red: it repeats some GETs, before the move too. Judge it by hand, and put the sentence for the text into `compared-2.txt`.

**If something is in the way**
- A new test folder: `mover30-make` names it and is red. Add it to `cut.txt` and `runs.txt`.
- The helpers do not apply: write `helpers.patch` again by hand. It adds `CreateDocumentComment`, `SeedUnreadIssueThread`, `ReplyToMessage` and `FollowUpMessage`.

**Browser tests and scripts.** `eight/browser.json` and `eight/scripts.json` list each file that uses an old route, as of main 8837d48fbf65. They are not part of the five pieces.
