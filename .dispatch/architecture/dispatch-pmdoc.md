---
title: Proof document schema (pmdoc)
parent: dispatch-server
depends_on: {contracts: build, dispatch-model: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/pmdoc]
---
`pmdoc` reads, renders, parses and edits the Proof document tree in Go. It holds the typed-block schema (`schema/blocks.json`) and the rules that give each block an id and repair the ids of a tree. The fixtures of its tests come from the headless engine of the browser editor (`gen`), so the tests hold `pmdoc` to what the browser editor reads and writes.
