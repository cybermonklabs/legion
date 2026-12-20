# blob-index

The index of a content-addressed blob store: where each blob lives, and a tombstone where a blob was deleted.

- `index/compaction.ts`: the compaction of the index.
- `index/compaction.test.ts`: the fast tests, `bun test index/compaction.test.ts`.
- `scripts/test-index.sh`: the full tests, `index/full.test.ts` on the fixture index.
