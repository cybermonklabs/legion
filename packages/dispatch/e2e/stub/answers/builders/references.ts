/** Builders for the reference graph's reads. */
import { defineTextBuilder } from "../answer";

/** `GET /api/v1/references`: one node and its edges; by default an issue's spec with no edge. */
export const references = defineTextBuilder(
  {
    name: "references",
    route: "/api/v1/references",
    method: "GET",
    status: 200,
  },
  {
    node: {
      kind: "artifact",
      id: "00000000-0000-4000-8000-000000000201",
      issue_key: "CORE-1",
      project: "CORE",
      ref: "dispatch://CORE-1/spec",
      made_by: [{ kind: "user", id: "alice", proven: true }],
      made_at: "2026-01-01T00:00:00Z",
      changed_by: [{ kind: "user", id: "alice", proven: true }],
      changed_at: "2026-01-01T00:00:00Z",
      parent: { kind: "issue", id: "CORE-1", ref: "dispatch://CORE-1" },
      parent_version: null,
    },
    edges: [],
  }
);
