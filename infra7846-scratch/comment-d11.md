**Three steps whose bounds keep no second attempt below their job's limit less 1 minute (D11).** For implementer of task `setup`, to this issue's architect. Each is left without a new limit until you decide.

1. **`browser-image.yaml#build`, step 2 "install-crane".** The job's limit is 3 minutes, so the step can have 2. Its bound is two ladders (the release asset, then the ghcr copy), each 130 s of new attempts and one last attempt of the row's `max_time` of 60 s: 380 s. Two attempts of 60 s and the first wait (5 s) take 125 s, so no bound that keeps a second attempt fits in 120 s.
2. **`browser-image.yaml#build`, steps 4 "Decide whether to publish" and 8 "Tag and record the image this run leaves".** Each makes `registry_read` reads (one in step 4, two in step 8) on the 120-s read ladder. A read attempt has no time limit of its own today, so a hung attempt can take the whole step, and no window keeps a second attempt for certain.
3. **`ci-job-tool-fallback.yaml#tool-fallback`, step 5 "Stage the correct bytes of every row a case serves".** It makes 19 ladder fetches: 3,610 s at the bound, and 2,280 s with two attempts each. The job's limit is 22 minutes, so the step can have 21 (1,260 s).

Recommendation, with no job limit raised:
- Steps 4 and 8: each read attempt gets a limit of its own (`gh_read --bound 20`), and the read window shrinks to fit the step's 2 minutes (one read: 60 s; two reads: 40 s each). This keeps at least 3 attempts of each read, so it is the "smaller bounds" of D11 and needs no decision unless you object.
- Steps 2 and 5: the step takes its job's limit less 1 minute (2 and 21), and its ladders try again only within that limit, as R1 allows ("They try again only within the step's own time limit"). A short outage still passes; a single fetch is not sure of its second attempt. `step-limits.md` names both.
- The other choice for 2 and 5 is a larger job limit (3 to 8 minutes for `build`, 22 to 63 for `tool-fallback`), which D11 sends to the owner.
