---
title: Oh My Pi Legion plugin
parent: legion
depends_on: [envoy-client, contracts, pi-shared]
paths: [packages/pi-legion]
---

`src/session-reducers.ts` declares the controller-record reducer beside phase-stall and workspace notices.
The context hook reads bounded controller records through the canonical shared reducer/history helpers on its own session manager.
