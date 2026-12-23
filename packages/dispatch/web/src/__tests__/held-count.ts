import { useState } from "react";

export interface HeldCount {
  set: (count: number) => void;
}

export function heldCount(): HeldCount {
  return {
    set: () => {
      throw new Error("the component has not rendered");
    },
  };
}

export function useHeldCount(held: HeldCount): string {
  const [count, setCount] = useState(0);
  held.set = setCount;
  return `count ${count}`;
}
