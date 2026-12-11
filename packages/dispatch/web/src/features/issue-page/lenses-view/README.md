# Lens presentation

These components consume Task 23's v2 lens routes. They do not add a lens store, issue events,
document writes, or parent nodes to a view.

## API boundary

`lens-api.ts` reuses the generated contract types for `LensRead`, `LensReadKind`, `LensFindingRead`,
`RiskRead`, `LensChain`, `NodeLenses`, `LensInvocationInput`, `LensInvoked`, `LensFinding`,
`LensKindRead`, `LensKindSourceRead`, and `ReasoningAuthor`. The v2 handlers use the same Go
structures. `LensKindsRead` adds the catalogue's `{ items, total, limit, offset }` envelope, with
its wire-level nullable items list retained.

The boundary exports `LensApi`, `LensTransport`, `createLensTransport`, `defaultLensTransport`,
`createLensApi`, `defaultLensApi`, and `lensInvocationRequest`. Reads send the existing build and
display-tree headers. Writes call `api.send` under the bounds provided by `useKeyedWrite`.

- `listLensKinds`: `GET /api/v2/lens-kinds`, with no limit, for the whole catalogue.
- `getNodeLenses`: `GET /api/v2/lenses?on=<address>`.
- `getLensChain`: `GET /api/v2/lenses?chain=<lens address>`. Do not send `on` with `chain`.
- `invokeLens`: `POST /api/v2/issues/{canonical owning key}/lenses`.

`lensQueryKeys` provides `kinds()`, `on(address)`, and `chain(address)`.
`lensKindsQuery`, `nodeLensesQuery`, and `lensChainQuery` provide the query options. Only a menu
opening starts a catalogue read. Only opening a chain starts its chain read. Successful catalogue
and chain reads remain cached for the current QueryClient's lifetime, without background refresh.
A failure exposes Retry; reopening a failed catalogue can read it again.

When the shared client exposes these methods, its additive exports can remain three lines:

```ts
export { defaultLensApi } from "../features/issue-page/lenses-view/lens-api";
export { lensQueryKeys } from "../features/issue-page/lenses-view/lens-api";
export type { LensApi, LensTransport } from "../features/issue-page/lenses-view/lens-api";
```

## Host contract

- Mount `LensControl` only where the host draws its target. It applies `lensEligibility` itself,
  including block supertags. Pass the target's owning issue as `issueKey`, not necessarily the
  issue currently open. A finding can pass `triggeredBy` as its lens's address.
- Mount `LensList` under the node whose `NodeLenses` answer it receives, with `nodeDrawn` set from
  the host's membership. Its default placement is `row`; `parentLevel` is the parent's tree
  level. Pass `0` for lenses on the issue itself, which stand at the top level.
- Use `placement="margin"` inside a selected-text comment's thread, including in a filter.
  Use `placement="memo"` inside `MemoSurface`, alongside its sentences, and put `LensControl`
  in its `focusedActs`. Surface lenses and their children carry no `data-node-row`.
- The control re-reads the exact target with `nodeLensesQuery` after an accepted invocation,
  even if no node-lenses query is currently mounted. A host that owns a different displayed
  read supplies `reread(address)` instead. It receives the selected target's address, including
  a lens or finding inside a list, and replaces the default refresh. Do not also invalidate an
  issue query or wait for an event. Lens writes append no event.
- In `onLanded`, pass a focus landing's `id` to the matching list's `focusLensId`. This reveals
  later lens pages and focuses the new row or surface lens. The shared row-placement hook
  keeps it on screen. When the host pages canonical children instead, reveal that placement
  before focusing it. A status landing is not a row: filters keep focus on the source and the
  control draws one status sentence linking to Graph. Do not navigate automatically.
- `name(address)` supplies the whole words of already-read check and node references. It must
  not create extra reads during rendering. Unresolved references keep a kind-word chip and a
  Graph destination; they are not dropped or printed as storage tokens.
- `ConstraintList` consumes the host's constraint records and draws them as Graph roots.
  `ConstrainedBy` consumes bound chips in Conversation, Graph and Spec. A catalogue constraint
  is plain unlinked words. `onOpenNode` lets a drawn constraint receive focus directly.

`lensGraphHref` emits `/issues/{key}/graph?issue_page=new&node=<stored node id>` via
`URLSearchParams`. The shell's Graph address resolver must read `node` as a stored identity.
`LensList` does not change the shell, `ViewGraphSlot`, `ViewDocumentsSlot`, Details, or the shared
`NODE_REFERENCES_WORDS` table. Those files have separate ownership. The table must provide the
plain kind and edge words required by LI-18 without changing Details' layout.

## Exports

- `lens-model.ts` values: `lensControlEligible`, `drawsLenses`, `lensNodeId`,
  `lensGraphHref`, `lensReference`, `projectLens`, `projectLensList`, `projectLensChain`,
  `lensCatalogueState`, `lensLanding`, `lensRefusal`, `lensInvokeReducer`, `constraintWords`.
- `../page-words.ts` supplies `LENS_WORDS` and registers its visible vocabulary.
- `lens-model.ts` types: `LensPlacement`, `LensTarget`, `LensChip`, `LensNameLookup`,
  `LensFindingModel`, `LensRiskModel`, `LensRowModel`, `LensChainCut`, `LensListModel`,
  `LensCatalogueState`, `LensLanding`, `LensRefusal`, `LensInvokeState`, `LensInvokeEvent`.
- `LensControl.tsx`: `LensControl`, `LensControlProps`.
- `LensList.tsx`: `LensList`, `LensListProps`, `LensLinks`.
- `LensRow.tsx`: `LensRow`, `LensRowProps`, `LensAttribution`, `renderLensText`, `LensTextRenderer`.
- `Constraints.tsx`: `ConstraintList`, `ConstrainedBy`.

`outline/lenses-view.test.tsx` covers the domain presentation and interaction portions of LI-01
through LI-20, including catalogue and invocation timed states, a 60-lens chain, and memo focus
in Conversation, Graph, and all four filters. The 390-pixel filter case uses a DOM host of that
width; viewport visibility, the closed mobile sheet, actual API persistence, shared Details
words, and shell routing still require the browser assertions after host integration.

No tests, typecheck, formatter, or browser were run in the implementation pod. The external
single-watcher build job owns verification.
