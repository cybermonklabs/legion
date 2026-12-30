import type { MenuItemProps } from "@legion/design/ui";
import { useRef } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";

export function useButtonKeys(): Pick<MenuItemProps, "onBlur" | "onKeyDown" | "onKeyUp"> {
  const spaceIsDown = useRef(false);
  return {
    onBlur: () => {
      spaceIsDown.current = false;
    },
    onKeyDown: (event) => {
      const { altKey, ctrlKey, key, metaKey } = event;
      if (key === " ") {
        event.preventDefault();
        event.preventBaseUIHandler();
        spaceIsDown.current = !inputMethodKey(event);
      } else if (key === "Enter" && (altKey || ctrlKey || metaKey)) event.preventBaseUIHandler();
    },
    onKeyUp: ({ currentTarget, key }) => {
      if (key !== " " || !spaceIsDown.current) return;
      spaceIsDown.current = false;
      currentTarget.click();
    },
  };
}
