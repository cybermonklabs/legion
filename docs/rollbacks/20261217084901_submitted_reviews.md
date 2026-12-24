# Rolling back the submitted reviews

When a rollback removes `20261217084901_submitted_reviews`, the way back drops the table of the reviews the daemon submitted.
The release before reads a review App's review by the footer in its body instead, and sets aside one whose footer names no head or a session other than the reviewer's. A review this release submits ends with a footer naming its session, head and entry, so the release before reads a reviewer's submitted review as it read the reviewer's own footer. A review submitted by a release that wrote no footer decides nothing after the rollback, and its reviewer reviews again.
