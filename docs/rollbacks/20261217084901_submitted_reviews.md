# Rolling back the submitted reviews

When a rollback removes `20261217084901_submitted_reviews`, the way back drops the table of the reviews the daemon submitted.
The release before reads a review App's review by the footer in its body instead, and sets aside one whose footer names no head; a review this release submitted carries no footer, so a round decided by such a submission is undecided after the rollback, and its reviewer reviews again.
