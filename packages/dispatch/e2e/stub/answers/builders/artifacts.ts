/** Builders for document read-mark answers. */
import { defineBuilder } from "../answer";

export const putMeDocumentRead = defineBuilder(
  {
    name: "putMeDocumentRead",
    route: "/api/v1/me/documents/{id}/read",
    method: "PUT",
    status: 200,
  },
  {
    artifact_id: "00000000-0000-4000-8000-000000000001",
    version: 1,
    read_at: "2026-01-01T00:00:00Z",
  }
);
