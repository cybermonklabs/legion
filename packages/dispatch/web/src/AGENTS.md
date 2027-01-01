See [Layout](../../ARCHITECTURE.md#layout) for the page layout rules and [Modules](../../ARCHITECTURE.md#modules) for shared code under this directory.

Run `bun run e2e:layout` from `packages/dispatch` to check that issue tabs fit and open their panels and that resizing an open Inbox approval raises no browser error.
Review page changes against the layout rules.

With `cancelRefetch: false`, TanStack Query's `refetch` and `fetchNextPage` join a read of the query that is already out, whichever of the two sent it, and settle with that read's result.
So in a query that is read in pages, do not take the result as the answer to your own request.
Compare what the query holds afterwards with what it held before, and ask again while the rows that you asked for are missing, as `#next` and `#read` in `features/refs/referenced-by-pages.ts` do.
