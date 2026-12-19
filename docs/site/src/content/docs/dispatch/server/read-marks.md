---
title: Read marks
---
## Read marks

A person's read marks of an issue and of a document only move forward, so a late or repeated write of an older mark takes no position back.
An issue's `last_read_seq` moves forward only: a lower mark keeps the stored position, and a mark that moves no position leaves `last_read_seq` out of the `changed` list of its `user_state.updated` event.
A document's read version moves forward only: a lower mark keeps the stored version and its `read_at`, and a mark at or above the stored version refreshes `read_at`.
The routes that write a read mark say so in their descriptions, which the HTTP API references list, and `TestLateReadMarkRoutesSayForwardOnly` (`internal/dispatch/api/late_read_mark_test.go`) holds each description to these rules.
