---
title: Skills
parent: legion
paths: [skills]
---
The Markdown instructions that guide the architect, the phase workers, the controller, and every agent using Dispatch and Envoy.

The two Legion skill catalogs ship together.
`packages/pi-shared/src/legacy-skills.json` names the legacy catalog, selected by default.
`role-skills.json` in that package names the rebuilt per-role rows and their pinned community sources.
Discovery selects one catalog from the launch's project-resolved role profile without hiding repository, deployment or Envoy skills.
