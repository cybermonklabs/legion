import type { ReactNode } from "react";

import type { ShellMountPlace } from "./contributions/mount";
import { MOUNTS } from "./mounts.generated";

export function ShellMounts({ place }: { place: ShellMountPlace }): ReactNode {
  return MOUNTS.filter((mount) => mount.place === place).map(({ id, Mount }) => <Mount key={id} />);
}
