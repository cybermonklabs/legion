import { beforeEach, describe, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  ArtifactDeleteFixture,
  DELETE_REFUSAL,
  DELETED_AT,
  DESIGN_ID,
  PRIMARY_REFUSAL,
  RESTORE_REFUSAL,
  RUNBOOK_ID,
  SESSION,
  SPEC_ID,
} from "./artifact-delete-fixture";
import { projectDocumentInventory } from "./dispatch-document-request";

const makeDirectory = temporaryDirectories("artifact-delete-command");

let fixture: ArtifactDeleteFixture;

beforeEach(() => {
  fixture = new ArtifactDeleteFixture(makeDirectory());
});

const WRITTEN_ID = "00000000-0000-4000-8000-000000000004";

function suggestedCommand(stdout: string, verb: string): string[] | undefined {
  const line = stdout.split("\n").find((line) => line.trimStart().startsWith(`dispatch ${verb} `));
  return line?.trim().split(/\s+/).slice(1);
}

function requireSuggestedCommand(stdout: string, verb: string): string[] {
  const command = suggestedCommand(stdout, verb);
  if (command === undefined) {
    throw new Error(`The output suggests no \`dispatch ${verb}\` command:\n${stdout}`);
  }
  return command;
}

const DESIGN_GONE =
  "ARTIFACT_DELETED: artifact design-md (design.md) was deleted by session ses-other at 2026-11-29T08:00:00Z; this Dispatch does not restore documents yet";

describe("a command that names a deleted document", () => {
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", DESIGN_ID],
  ])("dispatch doc-read by %s exits non-zero with the 410's words", async (_by, reference) => {
    fixture.deletedBefore(DESIGN_ID);

    const { code, stdout } = await fixture.run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      reference,
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(DESIGN_GONE);
    const inventory = "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true";
    const byId = `GET /api/v1/artifacts/${DESIGN_ID}`;
    expect(fixture.requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      ...(reference === DESIGN_ID ? [byId, inventory] : [inventory, byId]),
    ]);
  });

  test("dispatch doc-read of a project document by its id finds it among the deleted ones", async () => {
    fixture.deletedBefore(RUNBOOK_ID);

    const { code, stdout } = await fixture.run([
      "doc-read",
      "--project",
      "DSP",
      "--artifact",
      RUNBOOK_ID,
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("ARTIFACT_DELETED: artifact runbook-md (runbook.md) was deleted by");
    expect(fixture.requests).toEqual([
      `GET /api/v1/artifacts/${RUNBOOK_ID}`,
      `GET ${projectDocumentInventory("DSP", RUNBOOK_ID)}`,
    ]);
  });

  test.each(["artifact-delete", "artifact-restore"])(
    "%s resolves a deleted project filename through inclusive pages",
    async (command) => {
      fixture.deletedBefore(RUNBOOK_ID);
      const { code, stdout } = await fixture.run([
        command,
        "--project",
        "DSP",
        "--artifact",
        "runbook.md",
      ]);
      const inventory = `GET ${projectDocumentInventory("DSP", "runbook.md")}`;
      if (command === "artifact-delete") {
        expect(code, stdout).toBe(0);
        expect(stdout).toContain("is deleted by session ses-other");
        expect(fixture.requests).toEqual([
          inventory,
          `DELETE /api/v1/artifacts/${RUNBOOK_ID}`,
          "GET /api/v2/projects/DSP/artifacts?issue=none&include_deleted=true&limit=200&offset=0",
        ]);
      } else {
        expect(code).not.toBe(0);
        expect(stdout).toContain("RESTORE_NOT_AVAILABLE");
        expect(fixture.requests).toEqual([
          inventory,
          `POST /api/v1/artifacts/${RUNBOOK_ID}/restores`,
        ]);
      }
    }
  );

  test("inclusive project ambiguity reads every filtered page before choosing its refusal", async () => {
    fixture.documents.push(
      ...Array.from({ length: 201 }, (_, index) => ({
        id: `deleted-${index}`,
        slug: `deleted-${index}`,
        name: "shared.md",
        kind: "doc" as const,
        primary: false,
        issue: null,
        deleted: { at: "2026-11-29T08:00:00Z", by: { kind: "session", id: "ses-other" } },
      }))
    );
    const { code, stdout } = await fixture.run([
      "artifact-restore",
      "--project",
      "DSP",
      "--artifact",
      "shared.md",
    ]);
    expect(code).not.toBe(0);
    expect(stdout).toContain('"shared.md" names 201 documents on project DSP');
    expect(fixture.requests).toEqual([
      `GET ${projectDocumentInventory("DSP", "shared.md")}`,
      `GET ${projectDocumentInventory("DSP", "shared.md", 199)}`,
    ]);
  });

  test("a reference that names no document, live or deleted, keeps the refusal of the live ones", async () => {
    fixture.deletedBefore(DESIGN_ID);

    const { code, stdout } = await fixture.run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      "notes-md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(
      'document "notes-md" not found by slug; this issue\'s documents: spec (spec.md)'
    );
    expect(stdout).not.toContain("ARTIFACT_DELETED");
  });

  test("a failed project inventory preserves the service error for read and delete", async () => {
    fixture.deletedBefore(RUNBOOK_ID);
    fixture.refuseDeletedList = true;
    const read = await fixture.run(["doc-read", "--project", "DSP", "--artifact", RUNBOOK_ID]);
    expect(read.code).not.toBe(0);
    expect(read.stdout).toContain("BAD_REQUEST: the list failed");
    const removed = await fixture.run([
      "artifact-delete",
      "--project",
      "DSP",
      "--artifact",
      RUNBOOK_ID,
    ]);
    expect(removed.code).not.toBe(0);
    expect(removed.stdout).toContain("BAD_REQUEST: the list failed");
  });

  test("a failed list with deleted documents refuses both read and delete with the service error", async () => {
    fixture.deletedBefore(DESIGN_ID);
    fixture.refuseDeletedList = true;

    const read = await fixture.run(["doc-read", "--issue", "DSP-1", "--artifact", "design-md"]);
    const deleted = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design-md",
    ]);

    expect(read.code).not.toBe(0);
    expect(read.stdout).toContain("BAD_REQUEST: the list failed");
    expect(deleted.code).not.toBe(0);
    expect(deleted.stdout).toContain("BAD_REQUEST: the list failed");
    expect(fixture.stored(DESIGN_ID).deleted).toEqual({
      at: DELETED_AT,
      by: { kind: "session", id: "ses-other" },
    });
    expect(fixture.requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
    ]);
  });
});

describe("dispatch artifact-delete", () => {
  test("removes an untouched document for good and promises no restore", async () => {
    const { code, stdout } = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toContain("design.md (design-md) of DSP-1 was permanently removed.");
    expect(stdout).not.toContain("dispatch artifact-restore");
    expect(fixture.documents.find((document) => document.id === DESIGN_ID)).toBeUndefined();
    expect(fixture.requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `GET /api/v1/artifacts/${DESIGN_ID}`,
    ]);

    const refused = await fixture.run([
      "artifact-restore",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);
    expect(refused.code).not.toBe(0);
    expect(fixture.requests.some((request) => request.startsWith("POST "))).toBe(false);
  });

  test("a retained mark outside the flag is unchanged and the server refuses its restore", async () => {
    fixture.deletedBefore(DESIGN_ID);

    const { code, stdout } = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design-md",
    ]);

    expect(code, stdout).toBe(0);
    expect(fixture.lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_delete",
      details: {
        artifact: DESIGN_ID,
        deleted_at: DELETED_AT,
        deleted_by: { kind: "session", id: "ses-other" },
      },
    });
    expect(fixture.lastOutcome()?.details).not.toHaveProperty("changed");
    expect(stdout).toContain("design.md (design-md) of DSP-1 is deleted");
    expect(fixture.stored(DESIGN_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { at: DELETED_AT, by: { id: "ses-other" } },
    });
    expect(fixture.requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
    ]);

    const restore = requireSuggestedCommand(stdout, "artifact-restore");
    const refused = await fixture.run(restore);
    expect(refused.code).not.toBe(0);
    expect(refused.stdout).toContain(`RESTORE_NOT_AVAILABLE: ${RESTORE_REFUSAL}`);
    expect(fixture.stored(DESIGN_ID).deleted).toEqual({
      at: DELETED_AT,
      by: { kind: "session", id: "ses-other" },
    });
  });

  test("a written project document retains its text and can be restored with the suggested command", async () => {
    fixture.markedDeleteEnabled = true;
    const target = ["--project", "DSP", "--artifact", "runbook.md"];
    const deleted = await fixture.run(["artifact-delete", ...target]);
    expect(deleted.code, deleted.stdout).toBe(0);
    expect(deleted.stdout).toContain("runbook.md (runbook-md) of DSP/runbook-md is deleted");
    expect(fixture.stored(RUNBOOK_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { by: { id: SESSION } },
    });
    expect(fixture.stored(DESIGN_ID).deleted).toBeUndefined();
    const gone = await fixture.run(["doc-read", ...target]);
    expect(gone.code).not.toBe(0);
    expect(gone.stdout).toContain("ARTIFACT_DELETED");

    const restore = requireSuggestedCommand(deleted.stdout, "artifact-restore");
    const restored = await fixture.run(restore);
    expect(restored.code, restored.stdout).toBe(0);
    expect(restored.stdout).toContain("runbook.md (runbook-md) of DSP/runbook-md is live.");
    expect(fixture.stored(RUNBOOK_ID).deleted).toBeUndefined();
    expect(fixture.lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_restore",
      details: {
        artifact: RUNBOOK_ID,
        write_recipients: { known: true, items: [], event_ids: [] },
      },
    });
    const read = requireSuggestedCommand(restored.stdout, "doc-read");
    const result = await fixture.run(read);
    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("# On-call runbook\n\nRotate the duty phone.");
    expect(fixture.stored(RUNBOOK_ID).deleteCount).toBe(1);
    expect(fixture.requests).toContain(`POST /api/v1/artifacts/${RUNBOOK_ID}/restores`);
    expect(fixture.requests).toContain(`GET /api/v1/artifacts/${RUNBOOK_ID}/text`);
  });

  test("repeat delete keeps the mark and its restore command bypasses a live name collision", async () => {
    fixture.markedDeleteEnabled = true;
    fixture.deletedBefore(DESIGN_ID);
    const deleted = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      DESIGN_ID,
    ]);
    expect(deleted.code, deleted.stdout).toBe(0);
    expect(fixture.lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_delete",
      details: {
        artifact: DESIGN_ID,
        deleted_at: DELETED_AT,
        deleted_by: { kind: "session", id: "ses-other" },
      },
    });
    expect(fixture.stored(DESIGN_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { at: DELETED_AT, by: { id: "ses-other" } },
    });
    fixture.documents.push({
      id: "other-4",
      slug: "design-md-2",
      name: "design-md",
      kind: "doc",
      primary: false,
      issue: "DSP-1",
    });

    const restore = requireSuggestedCommand(deleted.stdout, "artifact-restore");
    const restored = await fixture.run(restore);
    expect(restored.code, restored.stdout).toBe(0);
    expect(fixture.stored(DESIGN_ID).deleted).toBeUndefined();
    expect(fixture.requests).toContain(`POST /api/v1/artifacts/${DESIGN_ID}/restores`);
  });

  test.each([400, 404] as const)("%i after delete does not prove removal", async (status) => {
    const args = ["artifact-delete", "--issue", "DSP-1", "--artifact", "design.md"];
    const document = fixture.stored(DESIGN_ID);
    const removal = await fixture.run(args);
    expect(removal.code, removal.stdout).toBe(0);
    expect(removal.stdout).toContain("design.md (design-md) of DSP-1 was permanently removed.");
    expect(fixture.documents.some(({ id }) => id === document.id)).toBe(false);
    fixture.documents.push(document);
    fixture.requests = [];

    fixture.markedDeleteEnabled = true;
    fixture.afterDelete = () => {
      fixture.artifactReadRefusal = status;
      fixture.refuseDeletedList = true;
    };
    const deleted = await fixture.run(args);

    expect(deleted.code, deleted.stdout).toBe(0);
    expect(fixture.stored(DESIGN_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { at: DELETED_AT, by: { kind: "session", id: SESSION } },
    });
    expect(fixture.requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `GET /api/v1/artifacts/${DESIGN_ID}`,
    ]);
    expect(deleted.stdout).toContain("could not confirm the document's state");
    expect(deleted.stdout.split("\n")).toContain(
      `dispatch api --path /api/v1/artifacts/${DESIGN_ID}/text`
    );
    expect(deleted.stdout).not.toContain("was permanently removed");
    expect(deleted.stdout).not.toContain("dispatch artifact-restore");
  });

  test.each([
    ["a written document", false, WRITTEN_ID, "ARTIFACT_NOT_UNTOUCHED", DELETE_REFUSAL],
    ["the spec outside the flag", false, SPEC_ID, "ARTIFACT_NOT_UNTOUCHED", PRIMARY_REFUSAL],
    ["the spec inside the flag", true, SPEC_ID, "ARTIFACT_NOT_DELETABLE", PRIMARY_REFUSAL],
  ] as const)("%s keeps the server's refusal", async (_case, enabled, id, refusal, message) => {
    fixture.markedDeleteEnabled = enabled;
    fixture.documents.push({
      id: WRITTEN_ID,
      slug: "written-md",
      name: "written.md",
      kind: "doc",
      primary: false,
      issue: "DSP-1",
      markdown: "# A written document",
    });
    const { code, stdout } = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      id,
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(`${refusal}: ${message}`);
    expect(fixture.stored(id).deleted).toBeUndefined();
    expect(fixture.requests.at(-1)).toBe(`DELETE /api/v1/artifacts/${id}`);
  });

  test("delete reports the mark made by another caller between lookup and DELETE", async () => {
    fixture.markedDeleteEnabled = true;
    fixture.deleteAnswer = () => {
      fixture.deletedBefore(DESIGN_ID);
      return new Response(null, { status: 204 });
    };

    const result = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain(
      "design.md (design-md) of DSP-1 is deleted by session ses-other"
    );
    expect(fixture.lastOutcome()?.details).not.toHaveProperty("changed");
    expect(fixture.stored(DESIGN_ID).deleteCount).toBe(1);
  });

  test("delete reports a live document if its follow-up finds a competing restore", async () => {
    fixture.markedDeleteEnabled = true;
    fixture.deleteAnswer = () => {
      fixture.deletedBefore(DESIGN_ID);
      delete fixture.stored(DESIGN_ID).deleted;
      return new Response(null, { status: 204 });
    };

    const result = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("design.md (design-md) of DSP-1 is live.");
    expect(suggestedCommand(result.stdout, "artifact-restore")).toBeUndefined();
    expect(fixture.stored(DESIGN_ID).deleteCount).toBe(1);
  });

  test("a delete stopped before its commit prints Dispatch's refusal and is sent once", async () => {
    const stopped =
      "the request ran past the 5s bound of one server transaction and was stopped before its commit, so nothing was written, and sending it again is safe";
    fixture.deleteAnswer = () =>
      Response.json({ code: "TRANSACTION_TIMEOUT", error: stopped }, { status: 503 });

    const { code, stdout } = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(`TRANSACTION_TIMEOUT: ${stopped}`);
    expect(stdout).not.toContain("may or may not have taken effect");
    expect(fixture.requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
    ]);
  });

  test("a delete whose commit's answer was lost says the outcome is unknown and that sending it again is safe", async () => {
    fixture.deleteAnswer = () =>
      Response.json(
        {
          code: "TRANSACTION_OUTCOME_UNKNOWN",
          error: "the 5s bound of one server transaction ended while the request's commit ran",
        },
        { status: 503 }
      );

    const { code, stdout } = await fixture.run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("TRANSACTION_OUTCOME_UNKNOWN: ");
    expect(stdout).toContain("outcome is unknown");
    expect(stdout).toContain("sending it again is safe");
    expect(stdout).not.toContain("may or may not have taken effect");
    expect(fixture.requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
    ]);
  });
});

describe("dispatch artifact-restore", () => {
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", DESIGN_ID],
  ])(
    "a restore of a deleted document named by %s exits non-zero with Dispatch's hold",
    async (_by, reference) => {
      fixture.deletedBefore(DESIGN_ID);

      const { code, stdout } = await fixture.run([
        "artifact-restore",
        "--issue",
        "DSP-1",
        "--artifact",
        reference,
      ]);

      expect(code).not.toBe(0);
      expect(stdout).toContain(`RESTORE_NOT_AVAILABLE: ${RESTORE_REFUSAL}`);
      expect(fixture.requests.slice(-1)).toEqual([`POST /api/v1/artifacts/${DESIGN_ID}/restores`]);
      expect(
        fixture.documents.find((document) => document.id === DESIGN_ID)?.deleted
      ).toBeDefined();
    }
  );

  test.each(["restored", "deleted"] as const)(
    "restore reports the live result when another caller %s between lookup and POST",
    async (competingWrite) => {
      fixture.markedDeleteEnabled = true;
      if (competingWrite === "restored") fixture.deletedBefore(DESIGN_ID);
      fixture.beforeRestore = (document) => {
        if (competingWrite === "restored") delete document.deleted;
        else fixture.deletedBefore(document.id);
      };

      const result = await fixture.run([
        "artifact-restore",
        "--issue",
        "DSP-1",
        "--artifact",
        "design.md",
      ]);

      expect(result.code, result.stdout).toBe(0);
      expect(result.stdout).toContain("design.md (design-md) of DSP-1 is live.");
      expect(fixture.lastOutcome()?.details).not.toHaveProperty("changed");
      expect(fixture.marksAtRestore).toEqual([competingWrite === "deleted"]);
      expect(fixture.stored(DESIGN_ID).deleted).toBeUndefined();
      expect(fixture.stored(DESIGN_ID).deleteCount).toBe(1);
    }
  );

  test("a restore of a live document is refused too", async () => {
    const { code, stdout } = await fixture.run([
      "artifact-restore",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(`RESTORE_NOT_AVAILABLE: ${RESTORE_REFUSAL}`);
  });

  test("a repeated restore changes nothing and its suggested command reads the live document", async () => {
    fixture.markedDeleteEnabled = true;
    fixture.deletedBefore(RUNBOOK_ID);
    const args = ["artifact-restore", "--project", "DSP", "--artifact", RUNBOOK_ID];
    const first = await fixture.run(args);
    expect(first.code, first.stdout).toBe(0);
    const repeated = await fixture.run(args);
    expect(repeated.code, repeated.stdout).toBe(0);
    expect(fixture.lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_restore",
      details: { artifact: RUNBOOK_ID },
    });
    expect(fixture.lastOutcome()?.details).not.toHaveProperty("changed");
    expect(repeated.stdout).toContain("runbook.md (runbook-md) of DSP/runbook-md is live.");
    expect(fixture.stored(RUNBOOK_ID)).toMatchObject({ deleteCount: 1 });
    expect(fixture.stored(RUNBOOK_ID).deleted).toBeUndefined();

    const read = requireSuggestedCommand(repeated.stdout, "doc-read");
    const result = await fixture.run(read);
    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("# On-call runbook\n\nRotate the duty phone.");
    expect(fixture.requests).toContain(`GET /api/v1/artifacts/${RUNBOOK_ID}/text`);
  });
});
