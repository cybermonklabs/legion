Notes of the implementer of `unused-writes`, 2 January 2027. They go with this branch only.

- The work is this commit's first parent. `.impl9/` holds the drivers; nothing of it goes to a pull request.
- `loop_job.sh` runs on the build cluster as the `--sh` command. It fetches this branch every 15 seconds and runs `.impl9/step.sh` at each new commit, so a repair needs no new staging.
- `two/uw_drive.py` and `two/uw_job.sh` are for the check `c-values-kept`: two whole builds on one database. Replace the four names between @ signs in `uw_job.sh` first.
- `gone.txt` names the tests that this work deletes.
- Order: pull request #22156 first, then this work, then the deletions for `final-drops`.
