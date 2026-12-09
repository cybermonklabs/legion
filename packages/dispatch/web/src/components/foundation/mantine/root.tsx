import "@mantine/core/styles.css";

import { MantineProvider } from "@mantine/core";
import type { ReactNode } from "react";

/** Mantine's provider around the app, and its stylesheet, as Mantine's getting-started guide
 *  sets them up: `@mantine/core/styles.css`, the styles of every component. */
export function RootMantine({ children }: { children: ReactNode }): ReactNode {
  return <MantineProvider>{children}</MantineProvider>;
}
