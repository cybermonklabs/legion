import type { ArtifactDeleteMode } from "../api/client";

export function documentDeleteMode(recoverable: boolean, deleteCount = 0): ArtifactDeleteMode {
  return { recoverable, deleteCount };
}
