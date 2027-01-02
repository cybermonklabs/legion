import { describe, expect, test } from "bun:test";
import type { Artifact, Version } from "@legion/contracts";
import { type FileKind, fileKind, storedType } from "./file-kind";

function version(mime: string | undefined): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-12-20T00:00:00Z",
    ...(mime === undefined ? {} : { mime }),
    named: false,
    number: 1,
    size: 10,
    summary: null,
  };
}

function artifact(name: string, kind: Artifact["kind"] = "file"): Artifact {
  return {
    created_at: "2026-12-20T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind,
    name,
    primary: false,
    project: "CORE",
    ref_key: "CORE-1/file",
    session_id: null,
    slug: "file",
    versions: null,
  };
}

function kindOf(name: string, mime?: string, kind: Artifact["kind"] = "file"): FileKind {
  return fileKind(artifact(name, kind), version(mime));
}

describe("the end of the name selects the kind", () => {
  test("the names MLproject and MLmodel are text, in any case", () => {
    expect(kindOf("MLproject", "application/octet-stream")).toBe("text");
    expect(kindOf("mlmodel", "application/octet-stream")).toBe("text");
    expect(kindOf("MLMODEL")).toBe("text");
  });
});

const byType: readonly (readonly [string, FileKind])[] = [
  ["text/html", "page"],
  ["application/pdf", "pdf"],
  ["text/markdown", "markdown"],
  ["text/x-markdown", "markdown"],
  ["text/csv", "csv"],
  ["text/tab-separated-values", "tsv"],
  ["application/json", "json"],
  ["text/x-anything", "text"],
  ["text/plain; charset=utf-8", "text"],
  ["image/svg+xml", "picture"],
  ["image/bmp", "picture"],
  ["video/x-anything", "video"],
  ["audio/x-anything", "audio"],
  [" Text/CSV ; charset=utf-8", "csv"],
  ["application/zip", "other"],
  ["image/tiff", "other"],
];

describe("the stored type selects the kind of a name the table does not list", () => {
  for (const [mime, kind] of byType) {
    // If this test fails because it is brittle, delete it.
    test(`${mime} is ${kind}`, () => {
      expect(kindOf("data", mime)).toBe(kind);
    });
  }

  test("a version with no stored type is other", () => {
    expect(kindOf("data")).toBe("other");
  });
});

describe("precedence", () => {
  test("report.html stored text/plain is page", () => {
    expect(kindOf("report.html", "text/plain")).toBe("page");
  });
  test("notes.txt stored text/html is text", () => {
    expect(kindOf("notes.txt", "text/html")).toBe("text");
  });
  test("archive.bin stored application/octet-stream is other", () => {
    expect(kindOf("archive.bin", "application/octet-stream")).toBe("other");
  });
  test("change.patch stored application/octet-stream is text", () => {
    expect(kindOf("change.patch", "application/octet-stream")).toBe("text");
  });
  test("an image artifact named x.bin is picture", () => {
    expect(kindOf("x.bin", "image/png", "image")).toBe("picture");
  });
  test("Chart.SVG is picture", () => {
    expect(kindOf("Chart.SVG", "application/octet-stream")).toBe("picture");
  });
  test("only the end after the last dot counts", () => {
    expect(kindOf("table.csv.bin", "application/octet-stream")).toBe("other");
    expect(kindOf("archive.tar.gz", "text/plain")).toBe("text");
  });
});

describe("storedType", () => {
  test("is the essence of the stored type, lower-cased", () => {
    expect(storedType(version(" Application/Zip ; x=1"))).toBe("application/zip");
  });
  test("is application/octet-stream for a version with none", () => {
    expect(storedType(version(undefined))).toBe("application/octet-stream");
    expect(storedType(version(""))).toBe("application/octet-stream");
  });
});
