import { expect, spyOn, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { render, screen } from "@testing-library/react";
import { api } from "../../api/client";
import { FileView } from "./FileView";
import { otherType } from "./file-words";

test.each([
  ["page", "site.html", "text/html"],
  ["pdf", "paper.pdf", "application/pdf"],
  ["markdown", "notes.md", "text/markdown"],
  ["csv", "rows.csv", "text/csv"],
  ["tsv", "rows.tsv", "text/tab-separated-values"],
  ["other", "model.bin", "application/octet-stream"],
] as const)(
  "a %s file is named by its stored type, and its bytes are not read",
  (_kind, name, mime) => {
    const read = spyOn(api, "getArtifactVersion");
    const version = {
      authors: [],
      created_at: "2026-09-09T00:00:00Z",
      mime,
      named: false,
      number: 1,
      sha256: "sha",
      size: 10,
      summary: null,
    };
    const artifact = {
      created_at: "2026-09-09T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-file",
      issue_key: "CORE-1",
      kind: "file",
      name,
      primary: false,
      project: "CORE",
      ref_key: `CORE-1/${name}`,
      session_id: null,
      slug: name,
      versions: [version],
    } satisfies Artifact;
    const view = render(<FileView artifact={artifact} version={version} />);
    try {
      expect(screen.getByText(otherType(mime))).toBeDefined();
      expect(read).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
);
