import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useNavigate } from "react-router-dom";

import { useFollowedHash } from "./followed-hash";

const SOURCE = "/projects/CORE/documents/order?version=1#b-block-1";

test("a link to the open address is followed again; Back and Forward between its two entries and a change of the address beside its hash are not", () => {
  const { result } = renderHook(() => ({ followed: useFollowedHash(), navigate: useNavigate() }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <MemoryRouter initialEntries={[SOURCE]}>{children}</MemoryRouter>
    ),
  });
  const first = result.current.followed;
  expect(first.hash).toBe("#b-block-1");

  act(() => void result.current.navigate(SOURCE));
  const second = result.current.followed;
  expect(second).toEqual(first);
  expect(second).not.toBe(first);

  act(() => void result.current.navigate(-1));
  expect(result.current.followed, "Back").toBe(second);
  act(() => void result.current.navigate(1));
  expect(result.current.followed, "Forward").toBe(second);

  act(() => void result.current.navigate(SOURCE, { replace: true }));
  const third = result.current.followed;
  expect(third).toEqual(second);
  expect(third).not.toBe(second);

  act(() => void result.current.navigate(SOURCE.replace("#", "&comment=c1#")));
  expect(result.current.followed).toBe(third);

  act(() => void result.current.navigate("#b-block-2"));
  expect(result.current.followed.hash).toBe("#b-block-2");
});
