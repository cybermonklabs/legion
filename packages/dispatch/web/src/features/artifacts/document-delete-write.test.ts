import { expect, spyOn, test } from "bun:test";
import { DeleteModeRefused, deleteConfirmedDocument } from "./document-delete-write";

const target = "/api/v1/artifacts/notes";
const byId = `${target}/text`;
const text = { markdown: "# Notes", token: "sha256:notes", unsettled: false, version: 1 };

const cases = [
  { label: "a changed mode", answer: () => Response.json({ ...text, document_delete: false }) },
  { label: "the same mode", answer: () => Response.json({ ...text, document_delete: true }) },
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
