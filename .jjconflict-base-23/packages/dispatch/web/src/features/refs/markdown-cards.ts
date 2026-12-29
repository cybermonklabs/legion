import { type ComponentType, createContext } from "react";

import type { AskBlockHost } from "../doc/typed-block-drawing";

export const TextAskCard = createContext<ComponentType<{ host: AskBlockHost }> | undefined>(
  undefined
);
