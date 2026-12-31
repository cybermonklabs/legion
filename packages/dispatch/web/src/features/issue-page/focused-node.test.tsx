import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import {
  type FocusedNode,
  FocusedNodeProvider,
  useFocusedNode,
  useLastFocusedNodeId,
  useSetFocusedNode,
} from "./focused-node";

test("a departing row cannot clear the destination's selection of the same row", () => {
  const origin: FocusedNode = { id: "CORE-1", text: "Earlier facts", type: "issue" };
  const destination: FocusedNode = { ...origin, text: "Current facts" };
  const { result } = renderHook(
    () => ({
      focused: useFocusedNode(),
      lastId: useLastFocusedNodeId(),
      setFocused: useSetFocusedNode(),
    }),
    { wrapper: FocusedNodeProvider }
  );

  act(() => result.current.setFocused(origin));
  expect(result.current.focused?.text).toBe("Earlier facts");

  act(() => {
    result.current.setFocused(destination);
    result.current.setFocused(undefined, origin);
  });
  expect(result.current.focused?.text).toBe("Current facts");

  act(() => result.current.setFocused(undefined, destination));
  expect(result.current.focused).toBeUndefined();
  expect(result.current.lastId).toBe("CORE-1");
});
