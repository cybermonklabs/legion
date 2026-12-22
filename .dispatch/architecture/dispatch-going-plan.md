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

The socket stores a proposal under its run's live lease and person grant.
The ordered waiting rows and their event commit together; replay of a run step
does not add a plan or an event. Only the owner can read the saved plan, at
`GET /api/v2/going-runs/{id}/plan` or with the run itself. These reads do not
refresh rows or approve changes.
