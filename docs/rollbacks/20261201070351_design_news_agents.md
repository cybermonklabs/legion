20261201070351_design_news_agents adds `design_news_told.agent`, `session` and `opening_mark` and keys the table by `(issue, audience, agent)`.
It adds `pending_task_deliveries.news_mark` and `carried_mark` and the sequence `design_news_opening_marks`.
It gives each holder row to the agent that holds its issue's phase and names the agent of each pending delivery's items and openings.
It adds the table `design_news_inherited` and the functions `design_news_recipient` and `design_news_standing`, and replaces six functions of `20261119203047_design_news`.
It touches none of the six columns, so the phase-entry rollback block holds over it.
To roll back past this migration, stop every daemon sharing the database and first run the way back in its migration header.
See [the design-news rollback](20261119203047_design_news.md#rolling-back-the-release-that-tells-a-holder-of-an-approved-new-version) for the rollback order, the records it folds and the permanent loss.
