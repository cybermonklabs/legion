import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { Activity, memo, type ReactNode, useLayoutEffect } from "react";

import { useKeepStart } from "./keep-start";

interface Row {
  readonly kind: "doc";
  readonly id: string;
}

const DOC_A: Row = { id: "doc-a", kind: "doc" };

const Column = memo(function Column({
  kept,
  onCommit,
}: {
  kept: Row | undefined;
  onCommit: (begun: boolean) => void;
  at: number;
}): ReactNode {
  const keepBegun = useKeepStart(
    () => kept,
    (row) => row.id
  );
  useLayoutEffect(() => {
    onCommit(keepBegun(DOC_A.id) !== undefined);
  });
  return null;
});

test("a keep that ends is still read by the later effects of the commit that ends it, and is gone at the next commit", () => {
  const commits: boolean[] = [];
  const onCommit = (begun: boolean) => commits.push(begun);
  const { rerender, unmount } = render(<Column kept={DOC_A} onCommit={onCommit} at={1} />);
  try {
    rerender(<Column kept={undefined} onCommit={onCommit} at={2} />);
    rerender(<Column kept={undefined} onCommit={onCommit} at={3} />);
    expect(commits).toEqual([true, true, false]);
  } finally {
    unmount();
  }
});

test("a keep that ends stays readable when the commit that ended it runs its effects again as its hidden tree shows again, and is gone at the next commit", () => {
  const commits: boolean[] = [];
  const onCommit = (begun: boolean) => commits.push(begun);
  const shown = (mode: "hidden" | "visible", kept: Row | undefined, at: number) => (
    <Activity mode={mode}>
      <Column kept={kept} onCommit={onCommit} at={at} />
    </Activity>
  );
  const { rerender, unmount } = render(shown("visible", DOC_A, 1));
  try {
    rerender(shown("visible", undefined, 2));
    rerender(shown("hidden", undefined, 2));
    rerender(shown("visible", undefined, 2));
    rerender(shown("visible", undefined, 3));
    expect(commits).toEqual([true, true, true, false]);
  } finally {
    unmount();
  }
});
