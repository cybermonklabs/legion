---
title: Eval registry
parent: dispatch-server
depends_on: [dispatch-delivery, dispatch-docs, dispatch-events, dispatch-legion, dispatch-model, dispatch-pmdoc, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/evals]
---
The eval registry: an eval is a number of a project, with its definition, its series and its readings (`evals.go`, migration `20261117100005_eval_registry`).
Nothing outside the package and its tests calls it yet: `cmd/dispatch` does not import it, so no route, boot step or background loop reads or writes an eval, and the registry's tables stay empty in this build.
A definition is append-only: each change, a target's among them, writes the next version, and a reader reads the newest, so every version a reader once saw stays readable (`Register`, `Current`).
A reading is append-only too: a correction is a new reading naming the one it replaces (`WriteReadings`).
A logged eval's day rows are kept by its readings write.
A computed eval's day rows are built by the day builders: the delivery and CI evals' from one day's delivery population (`delivery_days.go`), the Legion evals' from one day's stored Legion facts and filings (`legion_days.go`) and `unowned-p0`'s from the count of open P0 issues with no owner (`WriteUnownedP0Day`).
A reading logged under a computed eval's slug is stored and answered by its items alone (`evals.go`).
A read folds each listed series of a computed eval through the one fold its source names (`computed:<function>`), and each series of a logged eval through its own `agg` (`statistics.go`, `computedSources`).
The seeded catalogue is every computed eval: the delivery and CI evals, the six Legion evals and `unowned-p0` (`catalogue.go`), each with its method in `methods/<slug>.md`.
A project's `evals-md` document holds one section per eval, a `##` heading of its slug and the method block its version's `doc_block` names (`document.go`).
The package serves no request and makes none: its own files import no HTTP client (`imports_test.go`).

Its tables are created by these migrations, whose headers say what each column holds (`dispatch-store`).
`20261117100005_eval_registry`: `eval_versions`, one row per version of one definition, never updated, whose newest per eval the view `evals_current` reads; `eval_series`, one row per version of one series of one eval, the newest in `eval_series_current`; and `eval_readings`, one row per value logged under an eval, where a correction names the reading it corrects in `replaces` and its write sets `superseded_at` on that reading.
`20261117100006_eval_days`: `eval_days`, the stored per-day aggregates every window read folds, one row per owner, eval, writer, deploy repository, series, repository and day; `eval_day_members`, where each item a family of day rows counted was last counted; `eval_days_owed`, each day whose rows count an item a write of another day took from them; `eval_day_owners`, one row per owner key (`owners.go`, `OwnerKey`); and `eval_days_defaults`, the default repository each project's reads stand under, published, by which the views `eval_project_repos` and `eval_project_owners` and the function `eval_owner_readers` choose the owner keys a read of a project folds.
`20261117100012_eval_readings_changes`, `20261117100013_eval_versions_changes` and `20261117100014_eval_days_changes`: the triggers that log each write of an eval's readings, versions and day rows in the change log's outbox (`delivery_changes_pending`, `20261117100001_delivery_changes_pending`) as the kinds `eval_readings`, `eval_versions` and `eval_days`.
`20261117100021_eval_days_refresher`: the state of a day-row refresher, `eval_days_cursor`, `eval_days_walks`, `eval_days_serving` (which build's rules built each served family of day rows, and the first day they are not whole through) and `eval_days_settings` (the delivery settings the delivery and CI rows stand built under, and the deploy repository a read takes); and the state of its rebuilds, `eval_rebuilds`, `eval_rebuild_walks`, `eval_rebuild_firsts` and `eval_rebuild_reverify`, with what a rebuild stages in `eval_rebuild_days`, `eval_rebuild_members`, `eval_rebuild_range_figures` and `eval_rebuild_day_figures`.
No code of this build writes those twelve tables, and the window reads read two of them: `eval_days_serving` (`BuiltIn`) and `eval_days_settings` (`DeployRepoIn`).

Its writes are these, and nothing outside the package calls them yet.
`Store.WriteReadings` (`readings.go`) stores one batch of readings in one transaction, registers a slug no eval holds as a logged eval, and keeps a logged eval's day rows in the same transaction, the zero rows its readings leave owed among them, and deletes a row a correction leaves with no value (`days.go`: `writeDays`, `writeLoggedZeros`, `dropEmptiedRows`).
`Store.Register` (`register.go`) writes the next version of a definition and of the series it names, copying forward every field it leaves out, and refuses a field of a computed eval's computation (`computationField`).
The seed writes the catalogue into a project (`seed.go`): `Store.Ensure` in a transaction of its own and `Store.EnsureTx` in its caller's, and `UnseededProjects` names every project no seed has reached.
`writeProjectDays` (`day_rows.go`) writes the day builders' rows of one family for a set of project days in one transaction, and `writeProjectDay` writes one such day in a transaction of its own.
A series' zero row stands in the project's own rows alone (`ProjectDay.WithZeros`), and a repository's row stands only where its part of the day counts something (`repositoryRows`, R12).
What counts for a project only through a default repository is written under an owner key of its repository, which a read selects by the published defaults (`owners.go`), and the evals that read the deploy repository are kept for every repository that holds a delivery run (`deploy_repos.go`).
No code of this build publishes a default repository (`eval_days_defaults`), so a read of a project folds its own rows and the owner keys whose lists name it as a terminal.

Its reads are the window reads (`reads.go`), and no route calls them yet.
A caller can read several of them in one read-only snapshot, which `Store.BeginSnapshot` opens.
`CurrentIn` reads each eval's current definition and series, `EvalIn` and `EvalVersionsIn` one eval's current definition and its versions, and `Store.Method` the method its section holds (`document.go`).
`DayWindowIn` reads the day rows of each listed series over a window and a compare range, never the population, `FirstDaysIn` each series' first day, and `StoredRepos` the spellings the stored rows hold of each repository a read names.
`BuiltIn` reads how far the stored rows of each family are whole through, `Built.Withhold` makes a range that holds a day before today that those rows are not whole through answer no value, and `ItemsIn` reads the rows behind a number.
`delivery_targets.go` judges delivery numbers by the targets of evals: `Store.DeployRepoEvals` reads the delivery evals of the project whose published default repository is the deploy repository, and `VerdictOf` judges a window by an eval's target.

The register write, the readings write and the seed take their eval locks first (`lockEval`, `lockEvals`, in the order of their keys, before any row lock), and a write of a section takes the owner lock of the project's `evals-md` after its eval locks (`lockDocument`).
The computed day-row writes take no eval lock: `writeDays` under `writeProjectDays` (`day_rows.go`) and `WriteUnownedP0Day` (`delivery_days.go`).
Their caller must run them one at a time.
A logged eval's day rows are written under its eval's lock.
No eval write takes the change log's lock: its change rows wait in the outbox, and a batch of the outbox is moved into the log after it commits (`store.go`'s `inWrite` and `drainChanges`).
`lock_order_test.go` runs two writers at once in the orders that once deadlocked.

`independent` is a second reading of the six Legion measures, written from the requirement's words rather than from the code that computes them, and imports neither `legion/metrics`, `legionfacts` nor `evals` (`independent/imports_test.go`), so a check that compares it with the registry's numbers can fail; `independent/cmd` prints it as JSON.

The edges are the store's pool, its owner lock and the tables above (`dispatch-store`); the delivery reads, measures and attribution the delivery and CI rows are built with, and the change log every eval write's changes are drained into (`dispatch-delivery`); the Legion day builders (`legion/metrics`), the daemon's observation fields and the session-title rule (`legion`), and the stored per-issue facts and filings the Legion rows read (`legionfacts`, `dispatch-legion`); the document service the `evals-md` sections are written through and the block tree their methods are parsed into (`dispatch-docs`, `dispatch-pmdoc`); the event broker (`dispatch-events`); the actors, events and edit operations it records (`dispatch-model`); and the stamp of a document event's references (`refs.QueueStamp`, `dispatch-refs`).
