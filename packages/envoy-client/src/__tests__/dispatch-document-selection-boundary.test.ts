import { expect, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { bearerCredential } from "../bearer";
import { dispatchClientFor } from "../dispatch-commands/context";
import { liveBlocks, resolveArtifact } from "../dispatch-commands/document-targets";
import { type ExecuteDispatchToolInput, executeDispatchTool } from "../dispatch-execute";
import { type DispatchClient, DispatchUnreachableError } from "../dispatch-http";
import { artifactBody } from "./dispatch-command-surface-responses";
import {
  classifyArtifactRequest,
  projectDocumentInventory,
  projectDocumentPage,
  serveFixtureRequest,
} from "./dispatch-document-request";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const raw = "45679a5e-8008-4fd4-b47a-3c4068255d29";
const otherId = "ca24f538-8c7e-4185-9936-a92b52c92959";
const metadata = `/api/v1/artifacts/${raw}`;
const body = `${metadata}/text`;
const owner = { kind: "project", project: "DSP" } as const;
const document = { ...artifactBody(), id: raw, issue_key: null, ref_key: "DSP/design-md" };
const markdown = "# Document body";
const deleted = { status: 410, code: "ARTIFACT_DELETED", fromDispatch: true };

function markedDeleted() {
  return Response.json(
    { code: deleted.code, error: "This document is marked deleted." },
    { status: deleted.status }
  );
}

function recordedCommand(
  tool: "dispatch_read" | "dispatch_doc_read",
  options: {
    readonly args?: ExecuteDispatchToolInput["args"];
    readonly reply?: (path: string, url: URL) => Response | Promise<Response> | undefined;
    readonly beforeResolve?: (client: DispatchClient, fetchImpl: typeof fetch) => Promise<void>;
    readonly probeRoute?: string;
  } = {}
) {
  let deliveredMetadata = false;
  const served: string[] = [];
  const refused: string[] = [];
  function reply(url: URL, wire: string): Response | Promise<Response> {
    const { pathname } = url;
    const injected = options.reply?.(pathname, url);
    if (injected !== undefined) return injected;
    switch (pathname) {
      case "/api/v1/whoami":
        return Response.json(WHOAMI_NO_CUT);
      case "/api/v1/references":
        return Response.json({ node: {}, edges: [] });
      case metadata:
        return Response.json(document);
      case body:
      case `${metadata}/versions/1`:
        return Response.json({ markdown, version: 1, token: "t", blocks: [] });
      case `${metadata}/asks`:
      case `${metadata}/comments`:
        return Response.json([]);
      case `/api/v2/artifacts/${raw}/reviews`:
        return Response.json({ items: [], total: 0, limit: 200, offset: 0 });
      default:
        throw new Error(`Unexpected fixture request: ${wire}`);
    }
  }
  async function answer(request: Request): Promise<Response> {
    const url = new URL(request.url);
    const wire = `${request.method} ${url.pathname}${url.search}`;
    const artifact = classifyArtifactRequest(request.method, url);
    if (artifact !== undefined) {
      const { id, metadata } = artifact;
      const allowed = id === undefined ? metadata : id === raw && (metadata || deliveredMetadata);
      if (!allowed) {
        refused.push(wire);
        throw new TypeError(`Unresolved document request: ${wire}`);
      }
      if (id !== undefined) served.push(wire);
    }
    const response = await reply(url, wire);
    if (artifact?.id === raw && artifact.metadata) {
      const candidate = response.ok
        ? ((await response
            .clone()
            .json()
            .catch(() => null)) as Artifact | null)
        : null;
      deliveredMetadata =
        candidate?.id === raw &&
        candidate.project === owner.project &&
        candidate.issue_key === null &&
        candidate.deleted_at === undefined;
    }
    return response;
  }
  const fetchImpl = Object.assign(
    (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const request = new Request(input, init);
      const requested = new URL(request.url);
      return serveFixtureRequest(
        options.probeRoute !== undefined && requested.pathname === metadata
          ? new Request(new URL(options.probeRoute, requested), request)
          : request,
        answer
      );
    },
    { preconnect: fetch.preconnect }
  );
  const input: ExecuteDispatchToolInput = {
    tool,
    args: { project: owner.project, artifact: raw, ...options.args },
    cwd: "/",
    host: "omp",
    env: {},
    config: { url: "https://dispatch.test", credential: bearerCredential("secret") },
    fetchImpl,
  };
  const result = (async () => {
    if (options.beforeResolve !== undefined)
      await options.beforeResolve(dispatchClientFor(input), fetchImpl);
    return executeDispatchTool(input);
  })().finally(() => {
    if (refused.length > 0) {
      throw new Error(`Document selection wire guard refused: ${refused.join(", ")}`);
    }
  });
  return { result, served, refused };
}

test("dispatch read probes the exact ID before returning the owned document summary", async () => {
  const { result, served } = recordedCommand("dispatch_read");
  expect((await result).text).toContain("Document: DSP / design.md");
  expect(served).toEqual([`GET ${metadata}`]);
});

const v2Document = `/api/v2/artifacts/${raw}`;

test.each([
  [v2Document, true],
  [`${v2Document}?as_of=2026-12-13T12:00:00Z`, true],
  [`/api/v2/artifacts/%34${raw.slice(1)}`, true],
  [`${v2Document}?include=text`, false],
  [`${v2Document}?include=blocks`, false],
  [`${v2Document}?include=foo`, false],
  [`/api/v2/%61rtifacts/${raw}?include=foo`, false],
  [`${v2Document}?as_of=2026-12-13T12:00:00Z&as_of=2026-12-13T12:00:00Z`, false],
  [`${v2Document}/versions/2`, false],
  [`${v2Document}//`, false],
  [`/api//v2/artifacts/${raw}?include=text`, false],
  [`/api/v2/artifacts//${raw}/versions/1`, false],
  [`/ws/doc/${raw}`, false],
  [`/ws/%64oc/${raw}`, false],
] as const)("document request classification at a real probe: %s", async (path, safe) => {
  const wire = `GET ${path}`;
  const { result, served, refused } = recordedCommand("dispatch_read", {
    probeRoute: path,
    reply: (route) => (route === path.split("?")[0] ? Response.json(document) : undefined),
  });
  if (safe) {
    expect((await result).text).toContain("Document: DSP / design.md");
    expect(served).toEqual([wire]);
    expect(refused).toEqual([]);
  } else {
    await expect(result).rejects.toThrow(`Document selection wire guard refused: ${wire}`);
    expect(served).toEqual([]);
    expect(refused).toEqual([wire, wire]);
  }
});

test("document request classification allows content for the exact resolved ID", async () => {
  const path = `/api/v2/artifacts/${raw}`;
  const { result, served, refused } = recordedCommand("dispatch_read", {
    reply: (route) => (route === path ? Response.json({ markdown }) : undefined),
    beforeResolve: async (client) => {
      await resolveArtifact(client, owner, raw);
      await client.readRoute(`${path}?include=text`);
    },
  });
  expect((await result).text).toContain("Document: DSP / design.md");
  expect(served).toEqual([`GET ${metadata}`, `GET ${path}?include=text`, `GET ${metadata}`]);
  expect(refused).toEqual([]);
});

test.each([
  "/api/v2/issues/DSP-1/artifacts?include=text",
  "/api/v1/issues/DSP-1/artifacts?include_deleted=true&include_deleted=true",
  "/api/v2/projects/DSP/artifacts?unlinked=true",
  "/api/v2/issues/DSP-1/artifacts/future",
  "/api/v2/projects/DSP/artifacts/future",
  "/api/v2/agents/session-1/artifacts/future",
] as const)("document request classification refuses scoped %s", async (route) => {
  const { result, served, refused } = recordedCommand("dispatch_read", {
    reply: (candidate) => (candidate === route.split("?")[0] ? Response.json([]) : undefined),
    beforeResolve: async (client) => {
      await client.readRoute(route).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${route}`);
  expect(refused).toEqual([`GET ${route}`, `GET ${route}`]);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("document request classification keeps encoded slashes inside the ID", async () => {
  const path = `/api/v2/artifacts/${raw}%2Fversions%2F1`;
  const { result, refused } = recordedCommand("dispatch_read", {
    beforeResolve: async (client) => {
      await resolveArtifact(client, owner, raw);
      await client.readRoute(path).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${path}`);
  expect(refused).toEqual([`GET ${path}`, `GET ${path}`]);
});

test("document request classification refuses a followed relative 307 before resolution", async () => {
  const start = "/api/v2/probe/redirect";
  const location = `../artifacts/${raw}?include=text`;
  const { result, refused, served } = recordedCommand("dispatch_read", {
    reply: (path) =>
      path === start
        ? new Response(null, { status: 307, headers: { Location: location } })
        : undefined,
    beforeResolve: async (client, request) => {
      await expect(client.readRoute(start)).rejects.toThrow("which this client does not follow");
      await request(`https://dispatch.test${start}`, { redirect: "follow" }).catch(() => undefined);
    },
  });
  const target = `GET /api/v2/artifacts/${raw}?include=text`;
  await expect(result).rejects.toThrow(`Document selection wire guard refused: ${target}`);
  expect(refused).toEqual([target]);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("document request classification follows a 307 to served metadata only in follow mode", async () => {
  const start = "/api/v1/projects/DSP/redirect";
  const target = "/api/v1/projects/DSP/artifacts";
  const missing = "/api/v1/projects/DSP/missing";
  const { result, refused } = recordedCommand("dispatch_read", {
    reply: (path) => {
      if (path === start || path === missing) {
        return new Response(null, {
          status: 307,
          headers: { Location: path === start ? "artifacts" : "nowhere" },
        });
      }
      if (path === target) return Response.json([document]);
      return undefined;
    },
    beforeResolve: async (client, request) => {
      await expect(client.readRoute(start)).rejects.toThrow("which this client does not follow");
      await expect(
        request(`https://dispatch.test${start}`, { redirect: "error" })
      ).rejects.toThrow();
      const followed = await request(`https://dispatch.test${start}`);
      expect(followed.status).toBe(200);
      expect(await followed.json()).toEqual([document]);
      await expect(request(`https://dispatch.test${missing}`)).rejects.toThrow(
        "Unexpected fixture request: GET /api/v1/projects/DSP/nowhere"
      );
    },
  });
  expect((await result).text).toContain("Document: DSP / design.md");
  expect(refused).toEqual([]);
});

test.each([
  ["live text", {}, [body]],
  [
    "a pinned version",
    { version: 1 },
    [`${metadata}/versions/1`, `/api/v2/artifacts/${raw}/reviews?limit=200&offset=0`],
  ],
] as const)("dispatch doc-read fetches %s after resolving the exact ID", async (_, args, paths) => {
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const { result, served, refused } = recordedCommand("dispatch_doc_read", {
    args,
    reply: (route) => {
      if (route !== metadata) return undefined;
      requested.resolve();
      return release.promise.then(() => Response.json(document));
    },
  });
  await Promise.race([
    requested.promise,
    result.then(() => {
      throw new Error("The command returned before requesting metadata.");
    }),
  ]);
  try {
    expect(served).toEqual([`GET ${metadata}`]);
    expect(refused).toEqual([]);
  } finally {
    release.resolve();
  }
  expect((await result).text).toContain(markdown);
  expect(served[0]).toBe(`GET ${metadata}`);
  expect(served.slice(1).sort()).toEqual(
    [
      ...paths.map((path) => `GET ${path}`),
      `GET ${metadata}/asks`,
      `GET ${metadata}/comments`,
    ].sort()
  );
});

test.each([
  [
    "an unknown ID",
    () => Response.json({ code: "ARTIFACT_NOT_FOUND", error: "Missing." }, { status: 404 }),
  ],
  ["a different returned ID", () => Response.json({ ...document, id: otherId })],
  ["the right ID on a different owner", () => Response.json({ ...document, project: "OTHER" })],
] as const)("dispatch doc-read cannot use %s", async (_, answer) => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    reply: (path) => (path === metadata ? answer() : undefined),
  });
  await expect(result).rejects.toThrow(`document with ID "${raw}" not found on this project`);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("dispatch doc-read does not resolve an ID before its selectors agree", async () => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    args: { ref: "dispatch://DSP/artifact/other" },
    reply: (path) =>
      path === "/api/v1/projects/DSP/artifacts/other"
        ? Response.json({ ...document, id: otherId, slug: "other", name: "other.md" })
        : undefined,
  });
  await expect(result).rejects.toThrow("Use only one selector.");
  expect(served).toEqual([`GET ${metadata}`]);
});

test("a typed 410 on the exact-ID probe does not release the document body", async () => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    reply: (path, url) => {
      if (path === metadata) return markedDeleted();
      if (path + url.search === projectDocumentInventory("DSP", raw)) {
        return projectDocumentPage(url, [
          { ...document, deleted_at: document.created_at, deleted_by: document.created_by },
        ]);
      }
      return undefined;
    },
  });
  await expect(result).rejects.toMatchObject(deleted);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("a typed 410 on the body is a refusal after successful selection", async () => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    reply: (path) => (path === body ? markedDeleted() : undefined),
  });
  await expect(result).rejects.toMatchObject(deleted);
  expect(served.slice(0, 2)).toEqual([`GET ${metadata}`, `GET ${body}`]);
});

test.each([
  [
    "metadata for a different ID",
    `/api/v1/artifacts/${otherId}`,
    {},
    (client: DispatchClient) => client.getArtifact(otherId),
  ],
  [
    "generic route",
    body,
    {},
    (client: DispatchClient) => client.readRoute(`/api/v1/artifacts/${raw}/text`),
  ],
  [
    "live blocks",
    `${body}?blocks=true`,
    { blocks: true },
    (client: DispatchClient) => liveBlocks(client, { id: raw, name: raw } as Artifact),
  ],
] as const)("the wire guard catches a %s send before resolution", async (_, path, args, send) => {
  let commandError: unknown;
  const { result, served, refused } = recordedCommand("dispatch_doc_read", {
    args,
    beforeResolve: async (client) => {
      await send(client).catch((error: unknown) => {
        commandError = error;
      });
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${path}`);
  expect(refused).toEqual([`GET ${path}`, `GET ${path}`]);
  expect(commandError).toBeInstanceOf(DispatchUnreachableError);
  expect(served[0]).toBe(`GET ${metadata}`);
  expect(served).toContain(`GET ${"blocks" in args ? `${body}?blocks=true` : body}`);
});

test("the wire guard refuses a body request while metadata is held", async () => {
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const heldRead = recordedCommand("dispatch_doc_read", {
    reply: (path) => {
      if (path !== metadata) return undefined;
      requested.resolve();
      return release.promise.then(() => Response.json(document));
    },
    beforeResolve: async (client) => {
      const selecting = resolveArtifact(client, owner, raw);
      await Promise.race([
        requested.promise,
        selecting.then(() => {
          throw new Error("Selection returned without requesting metadata.");
        }),
      ]);
      try {
        await expect(client.readRoute(body)).rejects.toBeInstanceOf(DispatchUnreachableError);
      } finally {
        release.resolve();
      }
      await selecting;
    },
  });
  await expect(heldRead.result).rejects.toThrow(
    `Document selection wire guard refused: GET ${body}`
  );
  expect(heldRead.refused).toEqual([`GET ${body}`, `GET ${body}`]);
  expect(heldRead.served.slice(0, 2)).toEqual([`GET ${metadata}`, `GET ${metadata}`]);
  expect(heldRead.served).toContain(`GET ${body}`);
});

test("resolving one ID does not authorize a v2 version request for another ID", async () => {
  const path = `/api/v2/artifacts/${otherId}/versions/1`;
  const { result, refused, served } = recordedCommand("dispatch_doc_read", {
    beforeResolve: async (client) => {
      await resolveArtifact(client, owner, raw);
      await client.readRoute(path).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${path}`);
  expect(refused).toEqual([`GET ${path}`, `GET ${path}`]);
  expect(served).toContain(`GET ${body}`);
});

test("an exact-ID probe does not authorize a body read or a write", async () => {
  const { result, served, refused } = recordedCommand("dispatch_doc_read", {
    reply: (path, url) => {
      if (path === metadata) return markedDeleted();
      if (path + url.search === projectDocumentInventory("DSP", raw)) {
        return projectDocumentPage(url, []);
      }
      return undefined;
    },
    beforeResolve: async (client) => {
      await expect(resolveArtifact(client, owner, raw)).rejects.toThrow(
        "not found on this project"
      );
      await client.readRoute(body).catch(() => undefined);
      await client.sendRoute("DELETE", metadata).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(
    `Document selection wire guard refused: GET ${body}, GET ${body}, DELETE ${metadata}`
  );
  expect(refused).toEqual([`GET ${body}`, `GET ${body}`, `DELETE ${metadata}`]);
  expect(served).toEqual([`GET ${metadata}`, `GET ${metadata}`]);
});
