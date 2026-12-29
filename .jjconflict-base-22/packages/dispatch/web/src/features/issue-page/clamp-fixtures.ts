import { act } from "@testing-library/react";

import type { IntersectionControl } from "../../__tests__/intersection-observer";

export async function measureNearWords(near: IntersectionControl): Promise<void> {
  act(() => {
    for (const element of near.observed()) {
      if (element.matches("[data-node-words]")) near.show(element);
    }
  });
  await act(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    window.requestAnimationFrame(() => resolve());
    return promise;
  });
}
