---
title: Proof document schema (pmdoc)
parent: dispatch-lib
depends_on: [contracts, dispatch-model, dispatch-text]
paths: [packages/envoy/internal/dispatch/pmdoc]
---

An agent edit reads only the top-level blocks it touches. Its sparse document holds stand-ins
for the others; the streamed block-id census supplies their ids for stamping and duplicate
checks. Every repair block the census names must be filled before stamping. The census keeps
counts separately only for repeated ids, and the stamp tracks passed blocks with a bitset rather
than building a second table of every id.

Positioned walk paths are borrowed for the duration of a visitor call. A visitor that retains a
path copies it. A splice's markdown owns its render buffer after the renderer's last use; no
renderer that exposes that string may be pooled or write the buffer again.
