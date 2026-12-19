import { expect, test } from "bun:test";
import {
  type MutationCacheNotifyEvent,
  type QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { signedInClient } from "../__tests__/reloaded-write";
import { useComposerSend } from "../features/conversation/useComposerSend";
import { useBoardMoves } from "../features/project/board-moves";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";

// What drawing the app's write hooks again costs the mutation cache. Each holder is written as a
// surface writes it: options built inline, so each render hands the hook a new options object,
// new functions and a new `mutationKey` array of the same hash. A hook that hands `useMutation`
// options of a new identity has its observer tell every subscriber of the mutation cache
// (`observerOptionsUpdated`) on each render, so each of those subscribers - every reader of pending
// writes - works once per holder drawn again.

const KEYED_HOLDERS = 500;
const BOARD_HOLDERS = 250;
const COMPOSER_HOLDERS = 250;
const HOLDERS = KEYED_HOLDERS + BOARD_HOLDERS + COMPOSER_HOLDERS;

/** The key of holder `index`'s writes: a new array at each call, of the same hash. */
const holderKey = (index: number): readonly unknown[] => [
  "write-hook-options-cost",
  `holder-${index}`,
];

/** Where each holder counts its draws. */
type Drawn = (index: number) => void;

/** A surface's keyed write (`useKeyedWrite`), its options written inline. */
function KeyedWriteHolder({ drawn, index }: { drawn: Drawn; index: number }): null {
  useKeyedWrite({
    inline: true,
    label: (name: string) => `Rename ${index} to ${name}`,
    method: "PATCH",
    mutationKey: holderKey(index),
    onError: () => undefined,
    scope: { id: "write-hook-options-cost" },
    write: () => Promise.reject(new Error("this row presses no write")),
  });
  drawn(index);
  return null;
}

/** A board's moves (`useBoardMoves`), whose writes the hook builds inline at each render. */
function BoardMovesHolder({ drawn, index }: { drawn: Drawn; index: number }): null {
  useBoardMoves(`P${index}`);
  drawn(index);
  return null;
}

/** A composer's send (`useComposerSend`), its key and outcomes written inline. */
function ComposerSendHolder({ drawn, index }: { drawn: Drawn; index: number }): null {
  useComposerSend(holderKey(index), {
    landed: () => undefined,
    refused: () => undefined,
  });
  drawn(index);
  return null;
}

function MixedHolders({ drawn }: { drawn: Drawn }): ReactNode {
  return [
    ...Array.from({ length: KEYED_HOLDERS }, (_, index) =>
      createElement(KeyedWriteHolder, { drawn, index, key: `keyed-${index}` })
    ),
    ...Array.from({ length: BOARD_HOLDERS }, (_, at) => {
      const index = KEYED_HOLDERS + at;
      return createElement(BoardMovesHolder, { drawn, index, key: `board-${index}` });
    }),
    ...Array.from({ length: COMPOSER_HOLDERS }, (_, at) => {
      const index = KEYED_HOLDERS + BOARD_HOLDERS + at;
      return createElement(ComposerSendHolder, { drawn, index, key: `composer-${index}` });
    }),
  ];
}

function withClient(client: QueryClient) {
  return ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
}

test("re-rendering 1,000 write holders whose inline options mean the same notifies the mutation cache 0 times", () => {
  const client = signedInClient();
  const draws = Array.from({ length: HOLDERS }, () => 0);
  const drawn: Drawn = (index) => {
    draws[index] = (draws[index] ?? 0) + 1;
  };
  const view = render(createElement(MixedHolders, { drawn }), { wrapper: withClient(client) });
  const events: MutationCacheNotifyEvent[] = [];
  const stopListening = client.getMutationCache().subscribe((event) => {
    events.push(event);
  });
  try {
    // A new element of the same props: every holder draws again and builds its options anew.
    view.rerender(createElement(MixedHolders, { drawn }));
  } finally {
    stopListening();
    view.unmount();
    client.clear();
  }
  const byType = new Map<string, number>();
  for (const { type } of events) byType.set(type, (byType.get(type) ?? 0) + 1);
  const types = [...byType].map(([type, count]) => `, ${count} ${type}`).join("");
  console.log(
    `${KEYED_HOLDERS} useKeyedWrite, ${BOARD_HOLDERS} useBoardMoves and ` +
      `${COMPOSER_HOLDERS} useComposerSend holders drawn again: ` +
      `${events.length} mutation-cache events${types}`
  );
  expect(draws).toEqual(Array.from({ length: HOLDERS }, () => 2));
  // Every event the re-render told the cache, by type: none at all, `observerOptionsUpdated` among
  // them.
  expect(Object.fromEntries(byType)).toEqual({});
});
