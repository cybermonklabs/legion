import { expect, spyOn, test } from "bun:test";
import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { SendStoppedError, writeUnderKey } from "../writes/keyed-write";
import {
  DeleteModeRefused,
  type DocumentDeleteDecision,
  DocumentDeleteUnconfirmed,
  deleteConfirmedDocument,
} from "./document-delete-write";

const target = "/api/v1/artifacts/notes";
const byId = `${target}/text`;
const issueList = "/api/v1/issues/CORE-1/artifacts?include_deleted=true";
const projectList = "/api/v1/projects/CORE/artifacts?include_deleted=true&unlinked=true";
const issueOwner = { kind: "issue", key: "CORE-1" } as const;
const projectOwner = { kind: "project", key: "CORE" } as const;
const issueArtifact: Artifact = {
  id: "notes",
  issue_key: "CORE-1",
  project: "CORE",
  session_id: null,
  ref_key: "CORE-1/notes",
  slug: "notes",
  name: "Notes",
  kind: "doc",
  primary: false,
  created_at: "2026-11-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  versions: [],
};
const projectArtifact: Artifact = {
  ...issueArtifact,
  issue_key: null,
  ref_key: "CORE/notes",
};

const missingTextBody =
  "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.";
const missingDeleteBody = "artifact not found";

function missingText() {
  return Response.json(
    { code: "ARTIFACT_TEXT_NOT_FOUND", error: missingTextBody },
    { status: 404 }
  );
}

const text = {
  markdown: "# Notes",
  token: "sha256:notes",
  unsettled: false,
  version: 1,
  delete_count: 0,
};

const cases = [
  { label: "a changed mode", answer: () => Response.json({ ...text, document_delete: false }) },
  { label: "the same mode", answer: () => Response.json({ ...text, document_delete: true }) },
  {
    label: "a newer restored generation",
    answer: () => Response.json({ ...text, document_delete: false, delete_count: 1 }),
  },
  {
    label: "an already marked document",
    answer: () => Response.json({ code: "ARTIFACT_DELETED" }, { status: 410 }),
  },
  { label: "an already removed document", answer: missingText, list: [] },
  { label: "a hidden document still on its issue", answer: missingText, list: [issueArtifact] },
];

test.each(cases)("a missing-route retry reads the document again and sees $label", async (row) => {
  const requests: string[] = [];
  const list = row.list;
  const answers = [
    () => Response.json({ ...text, document_delete: true }),
    () =>
      Response.json(
        {
          code: "NOT_FOUND",
          error: `no route for DELETE ${target}`,
          hint: "GET /api/v1 lists every route",
        },
        { status: 404 }
      ),
    row.answer,
    ...(list === undefined ? [] : [() => Response.json(list)]),
    () => new Response(null, { status: 204 }),
  ];
  const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
    const reply = answers[requests.length];
    requests.push(`${init?.method ?? "GET"} ${input}`);
    if (reply === undefined) throw new Error(`Unexpected request ${requests.at(-1)}`);
    return reply();
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );

  try {
    const error = await deleteConfirmedDocument(
      { id: "notes", recoverable: true, owner: issueOwner },
      { key: "delete-notes" },
      { attempted: false }
    ).catch((cause: unknown) => cause);
    const prefix = [`GET ${byId}`, `DELETE ${target}`, `GET ${byId}`];
    if (row.label === "a changed mode") {
      expect(error).toBeInstanceOf(DeleteModeRefused);
      expect(error).toMatchObject({ recoverable: false });
      expect(requests).toEqual(prefix);
    } else if (list !== undefined) {
      if (list.length === 0) expect(error).toBeUndefined();
      else expect(error).toBeInstanceOf(DocumentDeleteUnconfirmed);
      expect(requests).toEqual([...prefix, `GET ${issueList}`]);
    } else {
      expect(error).toBeUndefined();
      expect(requests).toEqual(
        row.label === "the same mode" ? [...prefix, `DELETE ${target}`] : prefix
      );
    }
  } finally {
    fetch.mockRestore();
  }
});

test.each([
  { label: "a delete committed then restored", committed: true, code: undefined },
  { label: "a gateway 404 while the document is still live", committed: false, code: undefined },
  {
    label: "an unrelated typed 404 while the document is live",
    committed: false,
    code: "SOURCE_NOT_FOUND",
  },
  {
    label: "a typed artifact 404 while the document is live",
    committed: false,
    code: "ARTIFACT_NOT_FOUND",
  },
  {
    label: "a typed artifact 404 and an absent text read",
    committed: false,
    code: "ARTIFACT_NOT_FOUND",
    textIsGone: true,
  },
])("a retry distinguishes $label from a new delete", async (row) => {
  const { code, committed } = row;
  const textIsGone = "textIsGone" in row && row.textIsGone;
  const trace: string[] = [];
  let count = 0;
  let writes = 0;
  const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
    if (input === byId) {
      if (textIsGone && writes === 2) {
        trace.push("GET absent");
        return Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 });
      }
      trace.push(`GET ${count}`);
      return Response.json({ ...text, document_delete: true, delete_count: count });
    }
    if (input === issueList) {
      trace.push("GET owner list");
      return Response.json([]);
    }
    expect(input).toBe(target);
    expect(init?.method).toBe("DELETE");
    trace.push("DELETE");
    if (++writes === 1) {
      if (committed) {
        count += 1;
        trace.push("other tab restored");
      }
      throw new TypeError("The connection dropped");
    }
    if (committed) return new Response(null, { status: 204 });
    return code === undefined
      ? new Response("Not found", { status: 404 })
      : Response.json({ code }, { status: 404 });
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  const decision = { id: "notes", recoverable: true, owner: issueOwner };
  const attempt = { attempted: false };
  try {
    const result = await writeUnderKey(
      (bounds) => deleteConfirmedDocument(decision, bounds, attempt),
      "delete-notes",
      { carried: null }
    ).then(
      () => ({ done: true }),
      (error: unknown) => ({ done: false, error })
    );
    if (committed) {
      expect(result).toEqual({ done: true });
      expect(trace).toEqual(["GET 0", "DELETE", "other tab restored", "GET 1"]);
    } else if (textIsGone) {
      expect(result).toEqual({ done: true });
      expect(trace).toEqual(["GET 0", "DELETE", "GET 0", "DELETE", "GET absent", "GET owner list"]);
    } else {
      expect(result).toMatchObject({ done: false, error: { cause: { status: 404 } } });
      expect(trace).toEqual(["GET 0", "DELETE", "GET 0", "DELETE", "GET 0"]);
    }
  } finally {
    fetch.mockRestore();
  }
});

const readbackCases: {
  readonly label: string;
  readonly owner?: DocumentDeleteDecision["owner"];
  readonly list?: { readonly url: string; readonly answer: () => Response };
  readonly answer?: () => Response;
  readonly done: boolean;
  readonly refusal?: string;
}[] = [
  {
    label: "the issue list refuses access",
    owner: issueOwner,
    list: {
      url: issueList,
      answer: () => Response.json({ error: "Issue access was removed." }, { status: 403 }),
    },
    done: false,
    refusal: "Issue access was removed.",
  },
  {
    label: "the issue list has the same slug under another ID",
    owner: issueOwner,
    list: {
      url: issueList,
      answer: () => Response.json([{ ...issueArtifact, id: "replacement" }]),
    },
    done: true,
  },
  {
    label: "the project's own list still has the exact ID",
    owner: projectOwner,
    list: {
      url: projectList,
      answer: () =>
        Response.json([
          { ...projectArtifact, slug: "renamed", deleted_at: "2026-11-11T00:00:00Z" },
        ]),
    },
    done: false,
  },
  {
    label: "the project's own list has no documents",
    owner: projectOwner,
    list: { url: projectList, answer: () => Response.json([]) },
    done: true,
  },
  {
    label: "the list has an entry without an ID",
    owner: issueOwner,
    list: { url: issueList, answer: () => Response.json([{ slug: "notes" }]) },
    done: false,
  },
  {
    label: "the list is not readable JSON",
    owner: projectOwner,
    list: { url: projectList, answer: () => new Response("<html>Bad answer</html>") },
    done: false,
  },
  { label: "the owner is unknown", done: false },
  {
    label: "the follow-up text read finds a live document",
    owner: issueOwner,
    answer: () => Response.json({ ...text, document_delete: true }),
    done: false,
  },
];

test.each(readbackCases)("a DELETE 404 and hidden text: $label", async (row) => {
  const requests: string[] = [];
  const attempt = { attempted: false };
  const answers = [
    () => Response.json({ ...text, document_delete: true }),
    () => Response.json({ code: "ARTIFACT_NOT_FOUND", error: missingDeleteBody }, { status: 404 }),
    row.answer ?? missingText,
    row.list?.answer,
  ];
  const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
    const reply = answers[requests.length];
    requests.push(`${init?.method ?? "GET"} ${input}`);
    if (requests.length === 4) expect(init?.cache).toBe("no-store");
    if (reply === undefined) throw new Error(`Unexpected request ${requests.at(-1)}`);
    return reply();
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  try {
    const error = await writeUnderKey(
      (bounds) =>
        deleteConfirmedDocument(
          { id: "notes", recoverable: true, owner: row.owner },
          bounds,
          attempt
        ),
      "delete-notes",
      { carried: null }
    ).catch((cause: unknown) => cause);
    if (row.done) {
      expect(error).toBeUndefined();
    } else {
      expect(error).toBeInstanceOf(DocumentDeleteUnconfirmed);
      expect(error).toHaveProperty("message", expect.not.stringContaining(missingTextBody));
      expect(error).toHaveProperty("message", expect.not.stringContaining(missingDeleteBody));
      if (row.owner !== undefined) {
        expect(error).toHaveProperty("message", expect.stringContaining(row.owner.key));
      }
      if (row.refusal !== undefined) {
        expect(error).toHaveProperty("message", expect.stringContaining(row.refusal));
      }
    }
    expect(requests).toEqual([
      `GET ${byId}`,
      `DELETE ${target}`,
      `GET ${byId}`,
      ...(row.list === undefined ? [] : [`GET ${row.list.url}`]),
    ]);
  } finally {
    fetch.mockRestore();
  }
});

test("an unavailable check after a sent Delete still names the owner's list", async () => {
  const read = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(undefined);
  const remove = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
  try {
    const result = await deleteConfirmedDocument(
      { id: "notes", recoverable: true, owner: issueOwner },
      { key: "delete-notes" },
      { attempted: true }
    ).catch((cause: unknown) => cause);
    expect(result).toBeInstanceOf(DocumentDeleteUnconfirmed);
    expect(result).toHaveProperty("message", expect.stringContaining(issueOwner.key));
    expect(read).toHaveBeenCalledTimes(1);
    expect(remove).not.toHaveBeenCalled();
  } finally {
    read.mockRestore();
    remove.mockRestore();
  }
});

test.each(["Stop trying", "Cancel"])(
  "%s prevents a late owner list from finishing Delete",
  async (action) => {
    const abort = new AbortController();
    const requested = Promise.withResolvers<AbortSignal | null | undefined>();
    const ownerAnswer = Promise.withResolvers<unknown>();
    const requests: string[] = [];
    const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
      requests.push(`${init?.method ?? "GET"} ${input}`);
      if (requests.length === 1) return Response.json({ ...text, document_delete: true });
      if (requests.length === 2) return new Response("Not found", { status: 404 });
      if (requests.length === 3) return missingText();
      if (input !== issueList) throw new Error(`Unexpected request ${requests.at(-1)}`);
      const response = new Response();
      response.json = () => {
        requested.resolve(init?.signal);
        return ownerAnswer.promise;
      };
      return response;
    };
    const fetch = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
    );
    try {
      const result = deleteConfirmedDocument(
        { id: "notes", recoverable: true, owner: issueOwner },
        { key: "delete-notes", ...(action === "Stop trying" ? { stopSignal: abort.signal } : {}) },
        { attempted: false },
        action === "Cancel" ? { cancelled: abort.signal } : undefined
      ).catch((cause: unknown) => cause);
      const signal = await Promise.race([requested.promise, result]);
      expect(signal).toBeInstanceOf(AbortSignal);
      abort.abort();
      expect(signal).toHaveProperty("aborted", true);
      ownerAnswer.resolve([]);
      expect(await result).toBeInstanceOf(SendStoppedError);
      expect(requests).toEqual([
        `GET ${byId}`,
        `DELETE ${target}`,
        `GET ${byId}`,
        `GET ${issueList}`,
      ]);
    } finally {
      ownerAnswer.resolve([]);
      fetch.mockRestore();
    }
  }
);
