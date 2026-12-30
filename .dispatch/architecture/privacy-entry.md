---
title: Private project entry format
parent: envoy
paths: [packages/envoy/internal/privacyentry]
---

The shared codec reads private-project switch revisions and their Slack channel IDs.
A missing channel array means unknown; an empty array means no channels.
Dispatch's pass and listener readers use the same format.
