# Oh My Pi `outage/records-silent`: local files only

The architect decided on 2026-12-29 that this row has no database variant:

- [The first decision](dispatch://INFRA-8612/comment/bfe57643-1228-44a3-ae6a-8878c5fb4906): "run that row once, with local files, and count it."
- [The confirmation](dispatch://INFRA-8612/comment/0a47dbd5-40b7-4c88-b5c1-43f4451b9836): "The earlier decision stands", and "Drop the SQL adaptation."

For part C these count:

- `outage/records-silent` once, with local files. It also covers the start and the time with no mail.
- The three rows with a real silent save in the database: `outage/database-answers-again`, `outage/killed-in-the-save` and `handled/command-delay-store`.

The reason for the start: "If the database is silent at a start, Oh My Pi doesn't open the conversation at all, so our host never runs."

A fixture for both storages and its wire were drafted here and removed after the confirmation.
They were never integrated, built, type-checked or run, so they are evidence of nothing.
The original file fixture and the run lists were not changed.
