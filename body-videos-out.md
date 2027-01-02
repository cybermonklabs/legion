**Outcome:** the four videos of the docs site show and say the words that Dispatch uses since #21393.

**Why:** #21393 gives each thing in Dispatch one name, and these videos still show the old ones: "Needs you", "Blocked on you", "Requirements" and "questions" for asks (INFRA-10508).

**Change:**
- `broadcast-and-replies` and the broker's `walkthrough` have new pictures, with the voice and the words they had.
- `answer-an-ask` and `legion-issue-journey` have new pictures too, and lose four spoken lines, each with its picture. Two say "questions" for asks: "Your Inbox holds the questions agents are waiting on you to answer." and "The architect's questions come to your Inbox." The script of the other two had already changed and their voice had not: "and the merge closed it." and "The status follows each phase, with no click from you." The pages of the docs say what these lines said. `answer-an-ask` goes from 32 to 26 seconds, `legion-issue-journey` from 34 to 26.
- `walkthrough.ts` keeps the voice of a line whose words are in the published captions, cut from the published video, where no key for a new voice is set. `docs/site/media/README.md` says so.
- A clip of a video ends with its action. Before, its last picture was held two times.
- The broker's recorder stays on a page as long as each spoken line needs, also on a fast machine.

**Proven by:** the four committed videos, read as contact sheets of one picture every 2.5 seconds (every 5 seconds for the broker's), and the captions of all four, searched for each old word of #21393. None is left. "Decision block" stays in a caption: it is the block's own name.

**Not proven:**
- The sheets show no moment between two of their pictures.
- The pictures were recorded at `f43f2ab57415`. The later joins with `main` changed no text that the videos show; I read that in the changes of the pages, and did not record again.
- This branch holds the head of #21393, `cfa050636d4b`, so it shows that change too until #21393 is on `main`. It stays a draft until then.

## Verification

- `//docs/site:typecheck` and `//docs/site:build` at `dc6b4f56bc02`, on the remote route: passed.
- The format of the five changed scripts, one by one, in the pod: clean.
- The recordings name only `example-host-build`, `alice@example.com` and local addresses.

Checks: `dispatch results --issue INFRA-10508` at dc6b4f56bc0219dfb87b86ecd98c8fde34ee3ce6
