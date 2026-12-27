# Rolling back the submitted reviews

When a rollback removes `20261217084901_submitted_reviews`, the way back drops the table of the reviews the daemon submitted.
The release before reads a review App's review by the footer in its body instead.
It sets aside a review whose footer names no head, a head other than the pull request's current head, or a session other than the reviewer's recorded session.
It restores the reviewer's reviewed commit only where the footer also names the entry of the reviewer's ended run.
A review this release submits ends with a footer naming its session and head, and its entry where the reviewer's claim served one when it submitted, so the release before reads it as it read the reviewer's own footer, under the same conditions.
A review submitted by a release that wrote no footer decides nothing after the rollback, and its reviewer reviews again.
