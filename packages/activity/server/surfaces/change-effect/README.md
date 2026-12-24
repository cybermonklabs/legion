# Change effect

Change effect compares one repository before and after a selected merge or deployment.
The Activity shell retains its issue scope and window for navigation.
The comparison uses its own repository, UTC windows and evidence cutoff.

Get case IDs from `GET /api/change-effect/cases`.
Send a case ID or the full comparison input to `POST /api/change-effect`.
The Activity OpenAPI document gives the JSON shapes.

## Open a comparison from a marker

A merged pull request marker in the Timeline inspector, and a change marker in Overview, open this page with the change filled in.
Build such links with `changeEffectHref` in `web/src/surfaces/change-effect/link.ts`.
For a pull request number without a revision, the page reads `GET /api/change-effect/merge`.
That route returns the merge revision, the base branch and the push workflows that started on that revision.
The page then fills the destination, the workflow, seven-day windows on each side of the change, at least 20 measured results per window and at most 10% missing.
The reader enters the duration limits and says who set them.

## Measure and destination

Workflow duration measures one GitHub Actions run attempt from its recorded start to its recorded end.
The workflow path, trigger and optional head branch select attempts for both windows.
Windows include the start and exclude the end.
Pending, cancelled, skipped and stale attempts are unmeasured, not zero-duration results.
The store can count captured attempts but not certify the complete GitHub inventory.
The response shows what the store captured and the latest receipt it used.

The CI wait of a merged pull request is the union of the wait for the required checks on its exact merged head and its active landing-route interval.
The store does not reconstruct that union at an historical cutoff.
A configured case can supply a native replay archive for the exact repository and window.
The route checks the archive's observation time against the case cutoff.
It does not substitute workflow duration for CI wait.

Use `program:` followed by the exact program name to verify a deployment that Dispatch recorded.
Select a full branch ref such as `refs/heads/main` and a workflow file to verify that the workflow started on the expected revision.
For a GitHub environment, enter the environment name.
A successful workflow run is not a deployment receipt.
The verdict says whether the evidence meets the selected criteria.
It does not say the change caused the difference.

## Configure historical cases

Set `ACTIVITY_CHANGE_EFFECT_CASES` to a JSON array in the server's private environment file.
Each entry has `id`, `label` and `input` and may have `changeNumbers` for the pull requests to show.
Keep internal repository names, revisions and evidence out of the public checkout.
An optional `baselineArchive` or `comparisonArchive` for CI wait has `repository`, `window`, `observedAt`, `href`, `total` and `samples` in milliseconds.
Use the original archive link and the observation time from the source, not the import time.
The case list returns only the configured IDs and labels.

## Check the source queries

From `packages/activity`, run `ACTIVITY_SOURCE_SQL_TEST=1 bun test server/surfaces/change-effect/source-sql.test.ts` with a read-only `tq` login.
The test executes the production queries with synthetic inputs instead of production tables.
It does not need a local store.
