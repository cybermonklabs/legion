import type { ReactNode } from "react";

import { RootMantine } from "./mantine/root";
import { RootRadix } from "./radix/root";
import { RootToday } from "./today/root";

/** What the build's foundation (`foundation.ts`) needs around the app: Radix's tooltip
 *  provider, Mantine's provider and stylesheet, and nothing for today's components, Base UI or
 *  React Aria. */
export const FoundationRoot: (props: { children: ReactNode }) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? RootRadix
    : import.meta.env.VITE_FOUNDATION === "mantine"
      ? RootMantine
      : RootToday;
