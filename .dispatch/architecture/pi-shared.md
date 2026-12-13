---
title: Oh My Pi plugin interface
parent: legion
depends_on: [envoy-client]
paths: [packages/pi-shared]
---

The shared package owns `src/dropped-keys.ts`, the fixed-size omitted-key filter for both plugins' session reducers.
The filter's format and the reducers' `retains` strings define the persisted contract.
Readers that may name an omitted key use the host's history fence rather than return a truncated answer.
