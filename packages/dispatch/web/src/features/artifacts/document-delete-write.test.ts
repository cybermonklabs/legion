import { expect, spyOn, test } from "bun:test";
import { writeUnderKey } from "../writes/keyed-write";
import { DeleteModeRefused, deleteConfirmedDocument } from "./document-delete-write";

const target = "/api/v1/artifacts/notes";
const byId = `${target}/text`;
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
  {
    label: "an already removed document",
    answer: () => Response.json({ code: "ARTIFACT_TEXT_NOT_FOUND" }, { status: 404 }),
  },
];

test.each(cases)("a missing-route retry reads the document again and sees $label", async (row) => {
  const requests: string[] = [];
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
      { id: "notes", recoverable: true },
      { key: "delete-notes" },
      { attempted: false }
    ).catch((cause: unknown) => cause);
    const prefix = [`GET ${byId}`, `DELETE ${target}`, `GET ${byId}`];
    if (row.label === "a changed mode") {
      expect(error).toBeInstanceOf(DeleteModeRefused);
      expect(error).toMatchObject({ recoverable: false });
      expect(requests).toEqual(prefix);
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
  const decision = { id: "notes", recoverable: true };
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
      expect(trace).toEqual(["GET 0", "DELETE", "GET 0", "DELETE", "GET absent"]);
    } else {
      expect(result).toMatchObject({ done: false, error: { cause: { status: 404 } } });
      expect(trace).toEqual(["GET 0", "DELETE", "GET 0", "DELETE", "GET 0"]);
    }
  } finally {
    fetch.mockRestore();
  }
});
