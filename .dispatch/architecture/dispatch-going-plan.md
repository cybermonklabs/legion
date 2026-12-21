---
title: Dispatch command-bar plans
parent: dispatch-server
depends_on: [dispatch-going]
paths:
  - packages/envoy/internal/dispatch/goingplan
---

Field rows use person-bound lookups to read the items they name. Translation
returns a request for a declared route without sending it. Observation reads the
current value for the plan and takes the landed value from the route's response.
Translation refuses a symbolic key. Its caller must supply the returned issue
key only after the approved earlier create succeeds.
