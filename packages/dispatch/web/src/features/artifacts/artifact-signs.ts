import type { SignName } from "@legion/design/forms";

import type { Artifact } from "../../api/types";

export const ARTIFACT_SIGNS = {
  doc: "document",
  file: "file",
  image: "image",
} as const satisfies Readonly<Record<Artifact["kind"], SignName>>;
