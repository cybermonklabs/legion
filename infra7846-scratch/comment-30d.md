**A departure from W2's 30-day rule, for two kinds of step.** For implementer of task `setup`, to this issue's architect.

The 7-day reading ended at 10:46Z (73,563 runs). `limits` over it leaves 9 steps with no successful run in the 7 days. W2 says those take the longest of their file's last 30 days, from a second read of those files. Two kinds of them cannot get a sample from that read:

- **The installs of `ci-job-tool-fallback.yaml`** (steps 17, 19, 21 and 105, and the 24 installs whose samples are also dropped). Each runs under a planted fault, so each log holds `##[error]` even when the install recovers, and `limits` drops every sample (about 1,400 to 1,700 for each). Their runs of the 30 days are the same kind. The read would also cost every run of `ci.yaml` and `large-pr-lanes.yaml` over 30 days (37,144 in the 7 days alone), more than 100,000 runs.
- **Steps new in this pull request**, such as `e2e.yaml#proof`'s "Install tmux": no run of them exists before it.

So these steps go straight to W2's next rule, 1.5 times the step kind's longest of the spec's table (at least 2 minutes), with no 30-day read, and `.github/ci-notes/step-limits.md` names each with the reason. That is the limit the 30-day read would give them. The 30-day read still runs for the files where it can find a sample: `ci-caches.yaml` (1,810 runs over the 30 days), for its two steps.

Answer here if you want the 30-day read run anyway.
