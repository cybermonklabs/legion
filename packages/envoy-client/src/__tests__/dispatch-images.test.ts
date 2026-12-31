import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { truncateSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  DISPATCH_ASK_OPTIONS_MAX,
  DISPATCH_BLOCK_UNITS,
  DISPATCH_EVENT_BODY_MAX,
} from "@legion/contracts/dispatch-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { askOptionsProblem, fenceCloser } from "../dispatch-ask-input";
import {
  askOnceWithinDryRun,
  DRY_RUN_DEADLINE_MS,
  type DryRunVerdict,
} from "../dispatch-commands/context";
import { dispatchCommands } from "../dispatch-commands/table";
import { checkDispatchCall, type DispatchToolResult } from "../dispatch-execute";
import { DISPATCH_WRITE_RETRY, DispatchClient, DispatchServiceError } from "../dispatch-http";
import {
  forgetShownPictures,
  readPictures,
  shownPictureAddresses,
  shownPictures,
  uploadPictures,
} from "../dispatch-picture-tools";
import { pictureAddresses } from "../dispatch-pictures";
import { ToolInputError } from "../tool-input-errors";
import { executeDispatchTool } from "./whoami-stand-in";

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};
const session = "01a1058e-f14f-7684-87eb-3dc885955551";
const directory = temporaryDirectory("dispatch-images");

const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];
const JPEG = [0xff, 0xd8, 0xff, 0xe0];
const MiB = 1024 * 1024;

function file(name: string, bytes: readonly number[], size?: number): string {
  const location = path.join(directory, name);
  writeFileSync(location, new Uint8Array(bytes));
  if (size !== undefined) truncateSync(location, size);
  return location;
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const UPLOAD_ROUTES: Readonly<Record<string, string>> = {
  issues: "POST /api/v1/issues/{key}/artifacts",
  projects: "POST /api/v1/projects/{key}/artifacts",
  agents: "POST /api/v1/agents/{session_id}/artifacts",
};

function uploaded(pathname: string, artifact: Record<string, unknown>, number: number) {
  const [, , , owner = "", key] = pathname.split("/");
  const route = UPLOAD_ROUTES[owner];
  if (route === undefined) throw new Error(`no upload route for ${pathname}`);
  const where =
    owner === "projects" ? { project: key } : owner === "issues" ? { issue_key: key } : {};
  return routeAnswer(route, {
    artifact: { id: `artifact-${artifact.slug}`, ...where, ...artifact },
    version: { number },
  });
}

interface Upload {
  readonly path: string;
  readonly name: string;
  readonly type: string;
  readonly size: number;
}

interface FakeDispatchOptions {
  // The slug Dispatch gives a new upload of this name. Undefined slugs the name, as an empty
  // owner does; another slug stands for one an artifact no list shows already holds.
  readonly slug?: (name: string) => string | undefined;
  // The artifacts an owner's artifact list shows.
  readonly held?: readonly Record<string, unknown>[];
}

const ASK_PREFLIGHT_ROUTE = { method: "POST", path: "/api/v2/issues/{key}/asks/preflight" };
const EDIT_PREFLIGHT_ROUTE = { method: "POST", path: "/api/v2/asks/{id}/preflight" };

function dispatch(
  routes: (pathname: string, init: RequestInit) => Response | undefined = () => undefined,
  options: FakeDispatchOptions = {}
) {
  const requests: string[] = [];
  const uploads: Upload[] = [];
  const uploadFields: string[][] = [];
  const posted: Record<string, unknown>[] = [];
  const patched: Record<string, unknown>[] = [];
  const versions = new Map<string, number>();
  const fetchImpl = async (url: RequestInfo | URL, init: RequestInit = {}): Promise<Response> => {
    const target = new URL(String(url));
    const method = init.method ?? "GET";
    requests.push(`${method} ${target.pathname}`);
    const answered = routes(target.pathname, init);
    if (method === "POST" && !target.pathname.endsWith("/artifacts")) {
      const body = JSON.parse(String(init.body)) as Record<string, unknown>;
      posted.push(body);
      return answered ?? json({ id: "written-1", issue_key: "DSP-41", in_reply_to: null, ...body });
    }
    if (method === "PATCH") patched.push(JSON.parse(String(init.body)) as Record<string, unknown>);
    if (answered !== undefined) return answered;
    if (method === "GET" && target.pathname === "/api/v2") return json({ items: [] });
    if (method === "GET" && target.pathname.endsWith("/artifacts")) return json(options.held ?? []);
    if (method === "POST" && target.pathname.endsWith("/artifacts")) {
      const sent = new Uint8Array(await new Response(init.body).arrayBuffer());
      const form = await new Response(sent, {
        headers: init.headers as Record<string, string>,
      }).formData();
      const upload = form.get("file") as File;
      const partType = /name="file"; filename="[^"]*"\r\nContent-Type: ([^\r\n]+)/.exec(
        new TextDecoder("latin1").decode(sent)
      );
      const name = String(form.get("name"));
      const slug = options.slug?.(name) ?? name.toLowerCase().replace(/[^a-z0-9]+/g, "-");
      const number = (versions.get(slug) ?? 0) + 1;
      versions.set(slug, number);
      uploads.push({ path: target.pathname, name, type: partType?.[1] ?? "", size: upload.size });
      uploadFields.push([...form.keys()]);
      return json(uploaded(target.pathname, { slug, name }, number));
    }
    throw new Error(`unexpected request: ${method} ${target.pathname}`);
  };
  return {
    requests,
    uploads,
    uploadFields,
    posted,
    patched,
    fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
  };
}

function run(
  tool: string,
  args: Record<string, unknown>,
  fetchImpl: typeof fetch,
  sessionId = session
): Promise<DispatchToolResult> {
  return executeDispatchTool({
    tool,
    args,
    cwd: directory,
    host: "omp",
    sessionId,
    config,
    env: {},
    exec: async () => {
      throw new Error("no repository");
    },
    fetchImpl,
    writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => undefined },
  });
}

async function refusal(promise: Promise<unknown>): Promise<Error> {
  const outcome = await promise.then(
    () => undefined,
    (error: unknown) => error
  );
  if (!(outcome instanceof Error)) throw new Error("expected the call to be refused");
  return outcome;
}

describe("sending pictures", () => {
  test("a message uploads each picture to its issue in order and appends its lines after a blank line", async () => {
    const server = dispatch();
    const shot = file("shot.png", PNG);
    file("photo.png", JPEG);

    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "Before and after.", images: [shot, "photo.png"] },
      server.fetchImpl
    );

    expect(server.uploads).toEqual([
      {
        path: "/api/v1/issues/DSP-41/artifacts",
        name: "shot.png",
        type: "image/png",
        size: PNG.length,
      },
      {
        path: "/api/v1/issues/DSP-41/artifacts",
        name: "photo.png",
        type: "image/jpeg",
        size: JPEG.length,
      },
    ]);
    expect(server.posted.map((body) => body.body)).toEqual([
      "Before and after.\n\n" +
        "![shot.png](dispatch://DSP-41/artifact/shot-png@v1)\n" +
        "![photo.png](dispatch://DSP-41/artifact/photo-png@v1)",
    ]);
    expect(server.requests.at(-1)).toBe("POST /api/v1/issues/DSP-41/messages");
  });

  test("a picture sent again is the next version of its upload, and its line names that version", async () => {
    const server = dispatch();
    const shot = file("again.png", PNG);
    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "One.", images: [shot] },
      server.fetchImpl
    );
    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "Two.", images: [shot] },
      server.fetchImpl
    );
    expect(server.posted.map((body) => body.body)).toEqual([
      "One.\n\n![again.png](dispatch://DSP-41/artifact/again-png@v1)",
      "Two.\n\n![again.png](dispatch://DSP-41/artifact/again-png@v2)",
    ]);
  });

  test("a body the picture lines carry over a block bound is posted whole and refused by Dispatch", async () => {
    const over = `body block 1 (paragraph) is 1 characters over the ${DISPATCH_BLOCK_UNITS}-character block limit (${DISPATCH_BLOCK_UNITS + 1}/${DISPATCH_BLOCK_UNITS})`;
    const server = dispatch((pathname, init) =>
      pathname === "/api/v1/issues/DSP-41/messages" && init.method === "POST"
        ? json({ code: "CAP_EXCEEDED", error: over }, 400)
        : undefined
    );
    const shot = file("shot.png", PNG);
    const line = "![shot.png](dispatch://DSP-41/artifact/shot-png@v1)";
    const body = "x".repeat(DISPATCH_BLOCK_UNITS - 2 - line.length + 1);

    const failure = await refusal(
      run("dispatch_message", { issue: "DSP-41", body, images: [shot] }, server.fetchImpl)
    );

    expect(failure.message).toBe(over);
    expect(server.uploads.map((upload) => upload.name)).toEqual(["shot.png"]);
    expect(server.posted.map((posted) => posted.body)).toEqual([`${body}\n\n${line}`]);
  });

  test("sends the authored question and attachments beside the rendered question", async () => {
    const server = dispatch((pathname, init) => {
      if (pathname !== "/api/v1/issues/DSP-41/asks" || init.method !== "POST") return undefined;
      const { question } = JSON.parse(String(init.body)) as { question: string };
      return json({ id: "written-1", issue_key: "DSP-41", urgency: "med", question });
    });
    const shot = file("shot.png", PNG);
    const ref = "dispatch://DSP-41/message/0b6e0f4e-4e2c-4d55-9a7e-0e9b3a4c1d22";
    const question = "Look at this route.";
    const options = [{ label: "Yes", description: "Use the documented route." }];

    await run(
      "dispatch_ask",
      { issue: "DSP-41", question, ref, options, images: [shot] },
      server.fetchImpl
    );

    expect(server.posted).toMatchObject([
      {
        question: `${question}\n\nRef: ${ref}\n\n![shot.png](dispatch://DSP-41/artifact/shot-png@v1)`,
        authored_question: question,
        ref,
        options,
        pictures: [{ name: "shot.png", ref: "dispatch://DSP-41/artifact/shot-png@v1" }],
      },
    ]);
  });

  test("an older v1 server receives an ask's reference and picture in its question", async () => {
    const route = "/api/v1/issues/DSP-41/asks";
    const question = "Which route takes us to the ridge? 🧭";
    const ref = "dispatch://DSP-41/artifact/route-notes-md";
    const image = file("ridge.png", PNG);
    const server = dispatch((pathname, init) => {
      if (pathname !== route || init.method !== "POST") return undefined;
      const { question } = JSON.parse(String(init.body)) as { question: string };
      return json({ id: "written-1", issue_key: "DSP-41", urgency: "med", question });
    });

    const result = await run(
      "dispatch_ask",
      { issue: "DSP-41", question, ref, images: [image] },
      server.fetchImpl
    );

    expect(server.uploads.map(({ name }) => name)).toEqual(["ridge.png"]);
    expect(result.text).toContain(
      `${question}\n\nRef: ${ref}\n\n![ridge.png](dispatch://DSP-41/artifact/ridge-png@v1)`
    );
  });

  test("names every committed picture version when the ask is refused after preflight", async () => {
    const route = "/api/v1/issues/DSP-41/asks";
    const server = dispatch((pathname, init) => {
      if (pathname === "/api/v2") {
        return json({ items: [{ method: "POST", path: "/api/v2/issues/{key}/asks/preflight" }] });
      }
      if (init.method !== "POST") return undefined;
      if (pathname === "/api/v2/issues/DSP-41/asks/preflight") {
        return new Response(null, { status: 204 });
      }
      if (pathname === route)
        return json({ code: "ISSUE_CLOSED", error: "The issue closed." }, 409);
      return undefined;
    });
    const north = file("ridge-north.png", PNG);
    const south = file("ridge-south.png", PNG);
    const error = await refusal(
      run(
        "dispatch_ask",
        { issue: "DSP-41", question: "Which ridge should we cross?", images: [north, south] },
        server.fetchImpl
      )
    );
    expect(server.uploads.map(({ name }) => name)).toEqual(["ridge-north.png", "ridge-south.png"]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ status: 409, code: "ISSUE_CLOSED" });
    expect(error.message).toContain("dispatch://DSP-41/artifact/ridge-north-png@v1");
    expect(error.message).toContain("dispatch://DSP-41/artifact/ridge-south-png@v1");
  });

  test("an older v1 server receives a replacement reference with an explicit reword", async () => {
    const id = "a5c42000-0000-4000-8000-000000000042";
    const route = `/api/v1/asks/${id}`;
    const ref = "dispatch://DSP-42/artifact/southern-route-md";
    const question = `Will the route in ${ref}-draft stay open after dusk?`;
    const original = {
      id,
      issue_key: "DSP-41",
      question: "Which route is open now?",
      state: "open",
    };
    const server = dispatch((pathname, init) => {
      if (pathname !== route) return undefined;
      if (init.method === "PATCH") {
        const { question } = JSON.parse(String(init.body)) as { question?: string };
        return json({ ...original, question: question ?? original.question });
      }
      return json({ ask: original, replies: [], answers: [] });
    });

    const result = await run("dispatch_edit_ask", { ask: id, question, ref }, server.fetchImpl);

    expect(result.text).toContain(`${question}\n\nRef: ${ref}`);
  });

  test("a reference reword cannot write its footer into a block on an older v1 server", async () => {
    const id = "a5c42000-0000-4000-8000-000000000042";
    const route = `/api/v1/asks/${id}`;
    const original = "Which route is open now?";
    let storedQuestion = original;
    const server = dispatch((pathname, init) => {
      if (pathname !== route) return undefined;
      if (init.method === "PATCH") {
        const body = JSON.parse(String(init.body)) as { question: string };
        storedQuestion = body.question;
        return json({ id, issue_key: "DSP-41", state: "open", question: storedQuestion });
      }
      return json({
        ask: {
          id,
          issue_key: "DSP-41",
          state: "open",
          question: storedQuestion,
          block_id: "route-choice",
          block_artifact: { id: "source-document", primary: true, slug: "spec" },
        },
        replies: [],
        answers: [],
      });
    });

    const failure = await refusal(
      run(
        "dispatch_edit_ask",
        {
          ask: id,
          question: "Is the route open after dusk?",
          ref: "dispatch://DSP-41/artifact/route-notes-md",
          delete_count: 0,
        },
        server.fetchImpl
      )
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    expect(server.requests).toEqual([`GET ${route}`]);
    expect(storedQuestion).toBe(original);
  });

  test("a reference-only edit for an older v1 server is refused before any write", async () => {
    const id = "a5c42000-0000-4000-8000-000000000042";
    const route = `/api/v1/asks/${id}`;
    const ref = "dispatch://DSP-42/artifact/southern-route-md";
    const ask = { id, issue_key: "DSP-41", question: "Which route is open now?", state: "open" };
    const server = dispatch((pathname, init) => {
      if (pathname !== route) return undefined;
      if (init.method === "PATCH") {
        const { question } = JSON.parse(String(init.body)) as { question?: string };
        return question === undefined
          ? json({ code: "INVALID_ASK", error: "The legacy server refused the edit." }, 400)
          : json({ ...ask, question });
      }
      return json({ ask, replies: [], answers: [] });
    });

    const failure = await refusal(run("dispatch_edit_ask", { ask: id, ref }, server.fetchImpl));

    expect(failure).toBeInstanceOf(ToolInputError);
    expect(server.requests).toContain("GET /api/v2");
    expect(server.requests.filter((request) => request.startsWith("PATCH "))).toEqual([]);
  });

  test.each([
    ["replacement", { ref: "dispatch://DSP-41/artifact/southern-route-md" }],
    ["clearing", { ref: null }],
  ] as const)(
    "a server with no edit preflight gets no mixed reference %s, and its options stay",
    async (_, ref) => {
      const id = "a5c42000-0000-4000-8000-000000000042";
      const route = `/api/v1/asks/${id}`;
      const oldOptions = [{ label: "Ridge" }];
      let options = oldOptions;
      const question = "Which route is open now?\n\nRef: dispatch://DSP-41/artifact/old-route-md";
      const server = dispatch((pathname, init) => {
        if (pathname === route && init.method === "PATCH") {
          const body = JSON.parse(String(init.body)) as { options?: typeof oldOptions };
          options = body.options ?? options;
          return json({ id, issue_key: "DSP-41", question, state: "open", options });
        }
        if (pathname !== route) return undefined;
        return json({
          ask: { id, issue_key: "DSP-41", question, state: "open", options },
          replies: [],
          answers: [],
        });
      });

      const failure = await refusal(
        run(
          "dispatch_edit_ask",
          { ask: id, ...ref, options: [{ label: "River" }] },
          server.fetchImpl
        )
      );

      expect(failure).toBeInstanceOf(ToolInputError);
      expect(server.requests).toEqual([`GET ${route}`, "GET /api/v2"]);
      expect(server.patched).toEqual([]);
      expect(options).toEqual(oldOptions);
    }
  );

  test.each([
    [
      "--ref with --urgency",
      { ref: "dispatch://DSP-41/artifact/southern-route-md", urgency: "high" },
      { ref: "dispatch://DSP-41/artifact/southern-route-md", urgency: "high" },
    ],
    ["--clear-ref with --multiple", { ref: null, multiple: true }, { ref: "", multiple: true }],
  ] as const)(
    "a server with the edit preflight gets a mixed edit, %s, as one PATCH",
    async (_, change, sent) => {
      const id = "a5c42000-0000-4000-8000-000000000042";
      const route = `/api/v1/asks/${id}`;
      const ask = { id, issue_key: "DSP-41", question: "Which route is open now?", state: "open" };
      const server = dispatch((pathname, init) => {
        if (pathname === "/api/v2") return json({ items: [EDIT_PREFLIGHT_ROUTE] });
        if (pathname !== route) return undefined;
        return init.method === "PATCH" ? json(ask) : json({ ask, replies: [], answers: [] });
      });

      await run("dispatch_edit_ask", { ask: id, ...change }, server.fetchImpl);

      expect(server.requests).toEqual([`GET ${route}`, "GET /api/v2", `PATCH ${route}`]);
      expect(server.patched).toHaveLength(1);
      expect(server.patched[0]).toMatchObject(sent);
      expect(server.patched[0]).not.toHaveProperty("question");
      expect(server.posted).toEqual([]);
    }
  );

  // If this test fails because it is brittle, delete it.
  test("a file that is no picture, a missing file and one over 25 MiB are each refused by path, with nothing sent", async () => {
    const server = dispatch();
    const notes = file("notes.png", [0x6e, 0x6f, 0x74, 0x65, 0x73]);
    const huge = file("huge.png", PNG, 25 * MiB + 1);

    const failure = await refusal(
      run(
        "dispatch_comment",
        { issue: "DSP-41", body: "See these.", images: [notes, "missing.png", huge] },
        server.fetchImpl
      )
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    const problems = (failure as ToolInputError).problems;
    expect(problems).toHaveLength(3);
    expect(problems[0]).toBe(
      `images: ${notes} is not a PNG, JPEG, GIF or WebP picture (judged by its bytes, not its name)`
    );
    expect(problems[1]).toStartWith("images: missing.png cannot be read: ");
    expect(problems[2]).toBe(
      `images: ${huge} is 26,214,401 bytes, over the 25 MiB one Dispatch upload takes`
    );
    expect(server.requests).toEqual([]);
  });

  test("a GIF or a WebP is sent typed by its bytes, and another RIFF file is no picture", async () => {
    const server = dispatch();
    const RIFF = [0x52, 0x49, 0x46, 0x46, 0x24, 0x00, 0x00, 0x00];
    const gif = file("moving.gif", [0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00]);
    const webp = file("photo.webp", [...RIFF, 0x57, 0x45, 0x42, 0x50, 0x56, 0x50, 0x38, 0x20]);
    const wave = file("sound.webp", [...RIFF, 0x57, 0x41, 0x56, 0x45]);

    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "Both.", images: [gif, webp] },
      server.fetchImpl
    );
    const failure = await refusal(
      run("dispatch_message", { issue: "DSP-41", body: "Hear.", images: [wave] }, server.fetchImpl)
    );

    expect(server.uploads.map((upload) => upload.type)).toEqual(["image/gif", "image/webp"]);
    expect((failure as ToolInputError).problems).toEqual([
      `images: ${wave} is not a PNG, JPEG, GIF or WebP picture (judged by its bytes, not its name)`,
    ]);
  });

  test("a picture whose name is not ASCII is posted under the slug Dispatch gave it", async () => {
    const server = dispatch();
    const line = "![café.png](dispatch://DSP-41/artifact/caf-png@v1)";
    const body = "Here it is.";

    await run(
      "dispatch_message",
      { issue: "DSP-41", body, images: [file("café.png", PNG)] },
      server.fetchImpl
    );

    expect(server.posted.map((posted) => posted.body)).toEqual([`${body}\n\n${line}`]);
  });

  test("a picture of exactly 25 MiB, the most one Dispatch upload takes, is uploaded and posted", async () => {
    const server = dispatch();
    const largest = file("largest.png", PNG, 25 * MiB);

    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "Full size.", images: [largest] },
      server.fetchImpl
    );

    expect(server.uploads.map((upload) => upload.size)).toEqual([25 * MiB]);
    expect(server.posted.map((body) => body.body)).toEqual([
      "Full size.\n\n![largest.png](dispatch://DSP-41/artifact/largest-png@v1)",
    ]);
  });

  test("a file name holding brackets or a backslash still reads back as its picture", async () => {
    const server = dispatch();
    const names = ["shot [1].png", "half].png", "back\\slash.png"];

    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "Odd names.", images: names.map((name) => file(name, PNG)) },
      server.fetchImpl
    );

    expect(server.posted.flatMap((body) => pictureAddresses(String(body.body)))).toEqual([
      "dispatch://DSP-41/artifact/shot-1-png@v1",
      "dispatch://DSP-41/artifact/half-png@v1",
      "dispatch://DSP-41/artifact/back-slash-png@v1",
    ]);
  });

  test("a file name holding a backtick still renders as its own picture beside the next", async () => {
    const server = dispatch();

    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "Two.", images: [file("a`b.png", PNG), file("c`d.png", PNG)] },
      server.fetchImpl
    );

    const posted = String(server.posted[0]?.body);
    expect(posted).toBe(
      "Two.\n\n" +
        "![a\\`b.png](dispatch://DSP-41/artifact/a-b-png@v1)\n" +
        "![c\\`d.png](dispatch://DSP-41/artifact/c-d-png@v1)"
    );
    expect(pictureAddresses(posted)).toEqual([
      "dispatch://DSP-41/artifact/a-b-png@v1",
      "dispatch://DSP-41/artifact/c-d-png@v1",
    ]);
    expect([...Bun.markdown.html(posted).matchAll(/<img src="([^"]+)" alt="([^"]*)"/g)]).toEqual([
      expect.arrayContaining(["dispatch://DSP-41/artifact/a-b-png@v1", "a`b.png"]),
      expect.arrayContaining(["dispatch://DSP-41/artifact/c-d-png@v1", "c`d.png"]),
    ]);
  });

  test("a reply to a direct message uploads its pictures to this session's own conversation", async () => {
    const message = "6f1f4bb8-8d3c-4a35-9a0e-3b9e7c1d2f40";
    const server = dispatch((pathname, init) => {
      if (pathname !== `/api/v1/messages/${message}/reply`) return undefined;
      const body = JSON.parse(String(init.body)) as { body: string };
      return json({ id: "reply-1", body: body.body, in_reply_to: message });
    });
    const shot = file("screen.png", PNG);

    const result = await run(
      "dispatch_message",
      { in_reply_to: message, body: "Here it is.", images: [shot] },
      server.fetchImpl
    );

    expect(server.uploads.map((upload) => upload.path)).toEqual([
      `/api/v1/agents/${session}/artifacts`,
    ]);
    expect(server.requests.at(-1)).toBe(`POST /api/v1/messages/${message}/reply`);
    expect(result.details).toMatchObject({ message: "reply-1", posted: true });
    expect(result.text).toStartWith(`Replied to message ${message} with message reply-1.`);
  });

  test("a bare --reply-to to a direct post uploads its pictures to this session's own conversation", async () => {
    const post = "6f1f4bb8-8d3c-4a35-9a0e-3b9e7c1d2f40";
    const server = dispatch((pathname, init) => {
      if (pathname === `/api/v1/comments/${post}`) {
        return json({ comment: { id: post, issue_key: null, artifact_id: null }, replies: [] });
      }
      if (pathname !== `/api/v1/comments/${post}/direct-replies`) return undefined;
      const body = JSON.parse(String(init.body)) as { body: string };
      return json({ id: "reply-1", body: body.body, reply_to: post, answers: post });
    });
    const shot = file("screen.png", PNG);

    const result = await run(
      "dispatch_comment",
      { reply_to: post, body: "Here it is.", images: [shot] },
      server.fetchImpl
    );

    expect(server.uploads.map((upload) => upload.path)).toEqual([
      `/api/v1/agents/${session}/artifacts`,
    ]);
    expect(server.requests.at(-1)).toBe(`POST /api/v1/comments/${post}/direct-replies`);
    expect(result.details).toMatchObject({ comment: "reply-1", posted: true });
  });

  test("a bare --reply-to to an issue's comment uploads its picture to that issue", async () => {
    const comment = "6f1f4bb8-8d3c-4a35-9a0e-3b9e7c1d2f41";
    const server = dispatch((pathname) =>
      pathname === `/api/v1/comments/${comment}`
        ? json({ comment: { id: comment, issue_key: "DSP-42", artifact_id: null }, replies: [] })
        : undefined
    );

    await run(
      "dispatch_comment",
      { reply_to: comment, body: "Here it is.", images: [file("screen.png", PNG)] },
      server.fetchImpl
    );

    expect(server.uploads.map((upload) => upload.path)).toEqual([
      "/api/v1/issues/DSP-42/artifacts",
    ]);
    expect(server.posted).toMatchObject([
      {
        body: "Here it is.\n\n![screen.png](dispatch://DSP-42/artifact/screen-png@v1)",
        reply_to: comment,
      },
    ]);
  });

  test("a comment on a project document uploads its picture to that project", async () => {
    const document = {
      id: "doc-1",
      issue_key: null,
      project: "CORE",
      slug: "notes",
      name: "notes.md",
      kind: "doc",
      versions: [],
    };
    const server = dispatch((pathname, init) => {
      if (pathname === "/api/v1/projects/CORE/artifacts/notes") return json(document);
      if (pathname === "/api/v1/projects/CORE/artifacts" && init.method !== "POST") {
        return json([document]);
      }
      return undefined;
    });

    await run(
      "dispatch_comment",
      { project: "CORE", artifact: "notes", body: "This step.", images: [file("step.png", PNG)] },
      server.fetchImpl
    );

    expect(server.uploads.map((upload) => upload.path)).toEqual([
      "/api/v1/projects/CORE/artifacts",
    ]);
    expect(server.posted.map((body) => body.body)).toEqual([
      "This step.\n\n![step.png](dispatch://CORE/artifact/step-png@v1)",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("an upload Dispatch refuses fails the call naming its path, and nothing is posted", async () => {
    const server = dispatch((pathname, init) =>
      pathname === "/api/v1/issues/DSP-41/artifacts" && init.method === "POST"
        ? json({ code: "CAP_EXCEEDED", error: "upload too large" }, 413)
        : undefined
    );
    const shot = file("refused.png", PNG);

    const failure = await refusal(
      run("dispatch_message", { issue: "DSP-41", body: "Look.", images: [shot] }, server.fetchImpl)
    );

    expect(failure.message).toBe(
      `images: ${shot} was not uploaded: CAP_EXCEEDED: upload too large. Nothing was posted.`
    );
    expect(server.posted).toEqual([]);
  });

  const checkFirst =
    ". Nothing was posted: check whether the picture was uploaded before you run the call again, " +
    "which uploads it again.";

  // If this test fails because it is brittle, delete it.
  test("an upload that may have reached Dispatch is not said to have failed", async () => {
    let uploads = 0;
    const server = dispatch((pathname, init) => {
      if (pathname !== "/api/v1/issues/DSP-41/artifacts" || init.method !== "POST") return;
      uploads += 1;
      const status = uploads === 1 ? 502 : 429;
      return new Response(`<html>${status}</html>`, {
        status,
        headers: { "Content-Type": "text/html" },
      });
    });
    const shot = file("unsettled.png", PNG);

    const failure = await refusal(
      executeDispatchTool({
        tool: "dispatch_message",
        args: { issue: "DSP-41", body: "Look.", images: [shot] },
        cwd: directory,
        host: "omp",
        sessionId: session,
        config,
        env: {},
        exec: async () => {
          throw new Error("no repository");
        },
        fetchImpl: server.fetchImpl,
        writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [0], pause: async () => undefined },
      })
    );

    expect(uploads).toBe(2);
    expect(failure.message).toBe(
      `images: ${shot} may or may not have been uploaded: POST ` +
        "http://dispatch.test/api/v1/issues/DSP-41/artifacts answered 429 with a body that is not " +
        `Dispatch's error JSON ("429"), which looks like a proxy or gateway page rather than ` +
        `Dispatch's own answer${checkFirst}`
    );
    expect(server.posted).toEqual([]);
  });

  test("an upload a gateway answered 502 is not said to have failed", async () => {
    const server = dispatch((pathname, init) =>
      pathname === "/api/v1/issues/DSP-41/artifacts" && init.method === "POST"
        ? new Response("<html>502 Bad Gateway</html>", {
            status: 502,
            headers: { "Content-Type": "text/html" },
          })
        : undefined
    );
    const shot = file("gateway.png", PNG);

    const failure = await refusal(
      run("dispatch_message", { issue: "DSP-41", body: "Look.", images: [shot] }, server.fetchImpl)
    );

    expect(failure.message).toBe(
      `images: ${shot} may or may not have been uploaded: POST ` +
        "http://dispatch.test/api/v1/issues/DSP-41/artifacts answered 502 with a body that is not " +
        `Dispatch's error JSON ("502 Bad Gateway"), which looks like a proxy or gateway page ` +
        `rather than Dispatch's own answer${checkFirst}`
    );
    expect(server.posted).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("an upload Dispatch answered 500, or that failed in transport, says once that it may have landed", async () => {
    const shot = file("failed.png", PNG);
    for (const [answer, got] of [
      [
        (): Response => json({ code: "INTERNAL", error: "the upload failed" }, 500),
        "INTERNAL: the upload failed",
      ],
      [
        (): Response => {
          throw new TypeError("Unable to connect. Is the computer able to access the url?");
        },
        "POST http://dispatch.test/api/v1/issues/DSP-41/artifacts failed on its last attempt " +
          "(Dispatch at http://dispatch.test is unreachable: TypeError (message withheld). If the " +
          "Dispatch URL changed, restart this agent process so it picks up the new configuration.)",
      ],
    ] as const) {
      const server = dispatch((pathname, init) =>
        pathname === "/api/v1/issues/DSP-41/artifacts" && init.method === "POST"
          ? answer()
          : undefined
      );

      const failure = await refusal(
        run(
          "dispatch_message",
          { issue: "DSP-41", body: "Look.", images: [shot] },
          server.fetchImpl
        )
      );

      expect(failure.message).toBe(
        `images: ${shot} may or may not have been uploaded: ${got}${checkFirst}`
      );
      expect(server.posted).toEqual([]);
    }
  });

  test.each([
    [408, "may or may not have been uploaded", checkFirst],
    [503, "may or may not have been uploaded", checkFirst],
    [413, "was not uploaded", ". Nothing was posted."],
  ] as const)("an upload Dispatch answered %i %s", async (status, outcome, tail) => {
    const shot = file(`status-${status}.png`, PNG);
    const failure = await refusal(
      uploadPictures(
        [{ path: shot, name: path.basename(shot), file: Bun.file(shot, { type: "image/png" }) }],
        "DSP-41",
        async () => {
          throw new DispatchServiceError("REFUSED", status, "the upload was answered so");
        },
        { kind: "session", id: session }
      )
    );

    expect(failure.message).toBe(
      `images: ${shot} ${outcome}: REFUSED: the upload was answered so${tail}`
    );
  });

  test("an upload that landed with no answer to give says to run the call again, and nothing is posted", async () => {
    const lost = {
      ANSWER_NOT_KEPT:
        "Dispatch gives no copy of its answer, which was too large to keep or holds a comment or " +
        "a message that was deleted, or a document version name a delete replaced",
      KEY_COMMITTED: "its answer was lost on the way back",
    };
    for (const [code, landing] of [
      [
        "ANSWER_NOT_KEPT",
        (key: string) =>
          new Response(JSON.stringify({ code: "ANSWER_NOT_KEPT", error: "not kept" }), {
            status: 201,
            headers: {
              "Content-Type": "application/json",
              "Idempotency-Key": key,
              "Idempotency-Replayed": "?1",
            },
          }),
      ],
      [
        "KEY_COMMITTED",
        (key: string) =>
          new Response(
            JSON.stringify({
              code: "KEY_COMMITTED",
              error: "the write landed and its answer was lost",
            }),
            { status: 409, headers: { "Content-Type": "application/json", "Idempotency-Key": key } }
          ),
      ],
    ] as const) {
      let uploads = 0;
      const server = dispatch((pathname, init) => {
        if (pathname !== "/api/v1/issues/DSP-41/artifacts" || init.method !== "POST") return;
        uploads += 1;
        return uploads === 1
          ? json({ code: "UNAVAILABLE", error: "database unavailable" }, 503)
          : landing(new Headers(init.headers).get("Idempotency-Key") ?? "");
      });
      const shot = file("landed.png", PNG);

      const failure = await refusal(
        executeDispatchTool({
          tool: "dispatch_message",
          args: { issue: "DSP-41", body: "Look.", images: [shot] },
          cwd: directory,
          host: "omp",
          sessionId: session,
          config,
          env: {},
          exec: async () => {
            throw new Error("no repository");
          },
          fetchImpl: server.fetchImpl,
          writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [0], pause: async () => undefined },
        })
      );

      expect(uploads).toBe(2);
      expect(failure.message).toBe(
        `images: ${shot} was uploaded: POST ` +
          `http://dispatch.test/api/v1/issues/DSP-41/artifacts was made, but ${lost[code]} ` +
          `(${code}), so this command cannot print what it made: read it back with \`dispatch ` +
          "read`, or with the matching list for something it created. That was a picture " +
          "uploaded before this call's own write, so nothing else was written: run the call " +
          "again, which uploads it as its next version. Nothing was posted."
      );
      expect(server.posted).toEqual([]);
    }
  });

  test("the line a picture gets names the version Dispatch gave it, and Dispatch bounds the text", async () => {
    const over = `body block 1 (paragraph) is 1 characters over the ${DISPATCH_BLOCK_UNITS}-character block limit (${DISPATCH_BLOCK_UNITS + 1}/${DISPATCH_BLOCK_UNITS})`;
    const server = dispatch((pathname, init) => {
      if (pathname === "/api/v1/issues/DSP-41/artifacts" && init.method === "POST") {
        return json(uploaded(pathname, { slug: "shot-png", name: "shot.png" }, 12));
      }
      return pathname === "/api/v1/issues/DSP-41/messages" && init.method === "POST"
        ? json({ code: "CAP_EXCEEDED", error: over }, 400)
        : undefined;
    });
    const posted = "![shot.png](dispatch://DSP-41/artifact/shot-png@v12)";
    const body = "x".repeat(DISPATCH_BLOCK_UNITS - 2 - posted.length + 1);

    const failure = await refusal(
      run(
        "dispatch_message",
        { issue: "DSP-41", body, images: [file("shot.png", PNG)] },
        server.fetchImpl
      )
    );

    expect(failure.message).toBe(over);
    expect(server.posted.map((sent) => sent.body)).toEqual([`${body}\n\n${posted}`]);
  });
});

const ASK_ID = "a5c42000-0000-4000-8000-000000000042";
const ASK_ROUTE = `/api/v1/asks/${ASK_ID}`;
const ISSUE_ASKS = "/api/v1/issues/DSP-41/asks";
const ISSUE_UPLOADS = "/api/v1/issues/DSP-41/artifacts";
const CREATE_PREFLIGHT = "/api/v2/issues/DSP-41/asks/preflight";
const EDIT_PREFLIGHT = `/api/v2/asks/${ASK_ID}/preflight`;
const OLD_REF = "dispatch://DSP-41/artifact/old-route-md";
const NORTH_LINE = "![north.png](dispatch://DSP-41/artifact/north-png@v1)";
const REWORDED = "Is the route open after dusk?";
const PNG_HEADER = Buffer.from(PNG).toString("base64");

// Another artifact, one that no artifact list shows, already holds each name's own slug, so
// Dispatch gives every upload the next free one.
const retiredSlugs: FakeDispatchOptions = {
  slug: (name) => `${name.toLowerCase().replace(/[^a-z0-9]+/g, "-")}-2`,
};

type ListedRoute = { readonly method: string; readonly path: string };

function askDispatch(listed: readonly ListedRoute[], options: FakeDispatchOptions = {}) {
  return dispatch((pathname, init) => {
    if (pathname === "/api/v2") return json({ items: listed });
    if (init.method !== "POST") return undefined;
    if (pathname === CREATE_PREFLIGHT) return new Response(null, { status: 204 });
    if (pathname !== ISSUE_ASKS) return undefined;
    const { question } = JSON.parse(String(init.body)) as { question: string };
    return json({ id: "written-1", issue_key: "DSP-41", urgency: "med", question });
  }, options);
}

interface EditDispatchOptions extends FakeDispatchOptions {
  readonly listed?: readonly ListedRoute[];
  readonly fields?: Record<string, unknown>;
  readonly patch?: Response;
}

// An open ask on DSP-41 whose stored question is question.
function editDispatch(
  question: string,
  { listed = [], fields = {}, patch, ...options }: EditDispatchOptions = {}
) {
  const ask = { id: ASK_ID, issue_key: "DSP-41", state: "open", question, ...fields };
  return dispatch((pathname, init) => {
    if (pathname === "/api/v2") return json({ items: listed });
    if (pathname === EDIT_PREFLIGHT && init.method === "POST") {
      return new Response(null, { status: 204 });
    }
    if (pathname !== ASK_ROUTE) return undefined;
    if (init.method !== "PATCH") return json({ ask, replies: [], answers: [] });
    if (patch !== undefined) return patch;
    const sent = JSON.parse(String(init.body)) as { question?: string };
    return json({ ...ask, question: sent.question ?? ask.question });
  }, options);
}

// The dry run the CLI runs for --dry-run: the call's own checks, then the command's dry-run step.
async function dryRun(
  tool: "dispatch_ask" | "dispatch_edit_ask",
  args: Record<string, unknown>,
  fetchImpl: typeof fetch
): Promise<DryRunVerdict> {
  const checked = await checkDispatchCall({
    tool,
    args,
    cwd: directory,
    env: {},
    exec: async () => {
      throw new Error("no repository");
    },
    serverUrls: [config.url],
  });
  expect(checked.problems).toEqual([]);
  const step = dispatchCommands[tool].dryRun;
  if (step === undefined) throw new Error(`${tool} has no dry run`);
  return step({
    tool,
    args: checked.args,
    cwd: directory,
    owner: checked.owner,
    pictures: checked.pictures,
    deadline: AbortSignal.timeout(DRY_RUN_DEADLINE_MS),
    deadlineMs: DRY_RUN_DEADLINE_MS,
    actor: async () => ({ kind: "session", id: session }),
    client: () =>
      new DispatchClient(
        config.url,
        config.credential,
        fetchImpl,
        askOnceWithinDryRun(DRY_RUN_DEADLINE_MS)
      ),
  });
}

// The call's own check, which the CLI runs before the call and before a dry run's step.
function checkCall(tool: "dispatch_ask" | "dispatch_edit_ask", args: Record<string, unknown>) {
  return checkDispatchCall({
    tool,
    args,
    cwd: directory,
    env: {},
    exec: async () => {
      throw new Error("no repository");
    },
    serverUrls: [config.url],
  });
}

describe("asks check their pictures before any upload", () => {
  test("an ask on a server with the create preflight plans its uploads there and writes the addresses its uploads answered", async () => {
    const server = askDispatch([ASK_PREFLIGHT_ROUTE], retiredSlugs);
    const control = dispatch();
    const ridge = file("ridge.png", PNG);
    const question = "Which route takes us to the ridge?";

    await run("dispatch_ask", { issue: "DSP-41", question, images: [ridge] }, server.fetchImpl);
    await run(
      "dispatch_message",
      { issue: "DSP-41", body: "The ridge.", images: [ridge] },
      control.fetchImpl
    );

    const order = [
      "GET /api/v2",
      `POST ${CREATE_PREFLIGHT}`,
      `POST ${ISSUE_UPLOADS}`,
      `POST ${ISSUE_ASKS}`,
    ];
    // Other reads may come between them; these come in this order.
    expect(server.requests.filter((request) => order.includes(request))).toEqual(order);
    expect(server.requests).not.toContain(`GET ${ISSUE_UPLOADS}`);
    const [planned, created] = server.posted;
    expect(planned).toMatchObject({
      authored_question: question,
      uploads: [{ name: "ridge.png", size: PNG.length, mime: "image/png", header: PNG_HEADER }],
    });
    expect(planned).not.toHaveProperty("pictures");
    // The ask's upload sends the members a message's upload sends, and a message's upload names
    // no address for Dispatch to compare.
    expect(server.uploadFields).toHaveLength(1);
    expect(server.uploadFields).toEqual(control.uploadFields);
    const address = "dispatch://DSP-41/artifact/ridge-png-2@v1";
    expect(created).toMatchObject({
      question: `${question}\n\n![ridge.png](${address})`,
      authored_question: question,
      pictures: [{ name: "ridge.png", ref: address }],
    });
  });

  test("an ask on a server with no create preflight writes the address its upload answered, not the one the artifact list gave", async () => {
    const server = askDispatch([], retiredSlugs);
    const question = "Which route takes us to the ridge?";

    await run(
      "dispatch_ask",
      { issue: "DSP-41", question, images: [file("ridge.png", PNG)] },
      server.fetchImpl
    );

    const order = [
      "GET /api/v2",
      `GET ${ISSUE_UPLOADS}`,
      `POST ${ISSUE_UPLOADS}`,
      `POST ${ISSUE_ASKS}`,
    ];
    expect(server.requests.filter((request) => order.includes(request))).toEqual(order);
    expect(server.requests).not.toContain(`POST ${CREATE_PREFLIGHT}`);
    const address = "dispatch://DSP-41/artifact/ridge-png-2@v1";
    expect(server.posted).toMatchObject([
      {
        question: `${question}\n\n![ridge.png](${address})`,
        pictures: [{ name: "ridge.png", ref: address }],
      },
    ]);
  });

  test("on a server with no create preflight, a question its picture line takes over 1,000 units is refused before any upload", async () => {
    const question = "x".repeat(990);
    const accepted = askDispatch([]);
    await run("dispatch_ask", { issue: "DSP-41", question }, accepted.fetchImpl);
    expect(accepted.posted).toMatchObject([{ question }]);

    const server = askDispatch([]);
    const failure = await refusal(
      run(
        "dispatch_ask",
        { issue: "DSP-41", question, images: [file("ridge.png", PNG)] },
        server.fetchImpl
      )
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    expect((failure as ToolInputError).problems[0]).toStartWith("CAP_EXCEEDED:");
    expect(server.uploads).toEqual([]);
    expect(server.requests).not.toContain(`POST ${ISSUE_ASKS}`);
  });

  test("an ask's dry run on a server with the create preflight sends the preflight and uploads nothing", async () => {
    const server = askDispatch([ASK_PREFLIGHT_ROUTE]);

    const verdict = await dryRun(
      "dispatch_ask",
      { issue: "DSP-41", question: "Which ridge?", images: [file("ridge.png", PNG)] },
      server.fetchImpl
    );

    expect(verdict).toEqual({ kind: "passed" });
    expect(server.requests).toEqual(["GET /api/v2", `POST ${CREATE_PREFLIGHT}`]);
    expect(server.posted).toMatchObject([{ uploads: [{ name: "ridge.png" }] }]);
    expect(server.uploads).toEqual([]);
  });

  test("the call's own check counts the authored question and options, and leaves picture lines to the preflight, which knows whether the question shows each", async () => {
    const question = "Which ridge?";
    const fill = DISPATCH_EVENT_BODY_MAX - question.length - "North".length;
    const check = (description: string) =>
      checkDispatchCall({
        tool: "dispatch_ask",
        args: {
          issue: "DSP-41",
          question,
          options: [{ label: "North", description }],
          images: [file("ridge.png", PNG)],
        },
        cwd: directory,
        env: {},
        exec: async () => {
          throw new Error("no repository");
        },
        serverUrls: [config.url],
      });

    expect((await check("q".repeat(fill))).problems).toEqual([]);
    const over = (await check("q".repeat(fill + 1))).problems;
    expect(over).toHaveLength(1);
    expect(over[0]).toStartWith("CAP_EXCEEDED:");
    expect(over[0]).toContain(` ${DISPATCH_EVENT_BODY_MAX + 1} `);
  });

  test("an ask's dry run on a server with no create preflight refuses a question its picture line takes over 1,000 units", async () => {
    const server = askDispatch([]);

    const verdict = await dryRun(
      "dispatch_ask",
      { issue: "DSP-41", question: "x".repeat(990), images: [file("ridge.png", PNG)] },
      server.fetchImpl
    );

    expect(verdict.kind).toBe("refused");
    expect(verdict.kind === "refused" ? verdict.refusal : undefined).toBeInstanceOf(ToolInputError);
    expect(server.requests).toEqual(["GET /api/v2", `GET ${ISSUE_UPLOADS}`]);
    expect(server.uploads).toEqual([]);
  });

  test("edit-ask --image on a server with the edit preflight plans the uploads there and sends the pictures they answered", async () => {
    const server = editDispatch(`Which route is open now?\n\n${NORTH_LINE}`, {
      listed: [EDIT_PREFLIGHT_ROUTE],
      ...retiredSlugs,
    });

    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(server.requests).toEqual([
      `GET ${ASK_ROUTE}`,
      "GET /api/v2",
      `POST ${EDIT_PREFLIGHT}`,
      `POST ${ISSUE_UPLOADS}`,
      `PATCH ${ASK_ROUTE}`,
    ]);
    expect(server.posted).toHaveLength(1);
    expect(server.posted[0]).toMatchObject({
      uploads: [{ name: "south.png", size: PNG.length, mime: "image/png", header: PNG_HEADER }],
    });
    expect(server.posted[0]).not.toHaveProperty("pictures");
    expect(server.posted[0]).not.toHaveProperty("question");
    expect(server.patched).toHaveLength(1);
    expect(server.patched[0]?.pictures).toEqual([
      { name: "south.png", ref: "dispatch://DSP-41/artifact/south-png-2@v1" },
    ]);
    expect(server.patched[0]).not.toHaveProperty("question");
  });

  test("edit-ask --image sends a given delete_count with the edit and not with the preflight, which stores nothing", async () => {
    const server = editDispatch(`Which route is open now?\n\n${NORTH_LINE}`, {
      listed: [EDIT_PREFLIGHT_ROUTE],
    });

    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, images: [file("south.png", PNG)], delete_count: 2 },
      server.fetchImpl
    );

    expect(server.posted).toHaveLength(1);
    expect(server.posted[0]).toMatchObject({ uploads: [{ name: "south.png" }] });
    expect(server.posted[0]).not.toHaveProperty("delete_count");
    expect(server.patched).toHaveLength(1);
    expect(server.patched[0]?.delete_count).toBe(2);
  });

  test("edit-ask --image with --question on a server with no edit preflight writes the new picture lines in place of the old ones", async () => {
    const server = editDispatch(
      `Which route is open now?\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`,
      retiredSlugs
    );

    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, question: REWORDED, images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(server.requests).toEqual([
      `GET ${ASK_ROUTE}`,
      "GET /api/v2",
      `GET ${ISSUE_UPLOADS}`,
      `POST ${ISSUE_UPLOADS}`,
      `PATCH ${ASK_ROUTE}`,
    ]);
    expect(server.patched).toMatchObject([
      {
        question: `${REWORDED}\n\nRef: ${OLD_REF}\n\n![south.png](dispatch://DSP-41/artifact/south-png-2@v1)`,
        authored_question: REWORDED,
      },
    ]);
  });

  test("edit-ask --image with --question on a server with no edit preflight sends wording its picture line takes over 1,000 units, a limit that server holds only a new ask to", async () => {
    const server = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`);
    const question = "x".repeat(950);
    const rendered = `${question}\n\nRef: ${OLD_REF}\n\n![south.png](dispatch://DSP-41/artifact/south-png@v1)`;

    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, question, images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(rendered.length).toBeGreaterThan(1000);
    expect(server.uploads).toHaveLength(1);
    expect(server.patched).toMatchObject([{ question: rendered, authored_question: question }]);
  });

  test("edit-ask --image with --question on a server with no edit preflight refuses wording and options its picture line takes past the event limit, before any upload", async () => {
    const server = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`);
    const rendered = `${REWORDED}\n\nRef: ${OLD_REF}\n\n![south.png](dispatch://DSP-41/artifact/south-png@v1)`;
    const options = [
      {
        label: "North",
        description: "q".repeat(DISPATCH_EVENT_BODY_MAX - rendered.length - "North".length + 1),
      },
    ];

    const failure = await refusal(
      run(
        "dispatch_edit_ask",
        { ask: ASK_ID, question: REWORDED, options, images: [file("south.png", PNG)] },
        server.fetchImpl
      )
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    expect((failure as ToolInputError).problems[0]).toStartWith(
      "CAP_EXCEEDED: The question and options"
    );
    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2", `GET ${ISSUE_UPLOADS}`]);
    expect(server.uploads).toEqual([]);
    expect(server.patched).toEqual([]);
  });

  test("edit-ask --image without --question on a server with no edit preflight is refused before any upload", async () => {
    const server = editDispatch(`Which route is open now?\n\n${NORTH_LINE}`);

    const failure = await refusal(
      run("dispatch_edit_ask", { ask: ASK_ID, images: [file("south.png", PNG)] }, server.fetchImpl)
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2"]);
    expect(server.uploads).toEqual([]);
    expect(server.patched).toEqual([]);
  });

  test("edit-ask --clear-images on a server with the edit preflight sends one PATCH with an empty pictures list", async () => {
    const server = editDispatch(`Which route is open now?\n\n${NORTH_LINE}`, {
      listed: [EDIT_PREFLIGHT_ROUTE],
    });

    await run("dispatch_edit_ask", { ask: ASK_ID, images: null }, server.fetchImpl);

    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2", `PATCH ${ASK_ROUTE}`]);
    expect(server.patched).toHaveLength(1);
    expect(server.patched[0]?.pictures).toEqual([]);
    expect(server.patched[0]).not.toHaveProperty("question");
    expect(server.uploads).toEqual([]);
  });

  test("edit-ask --clear-images on a server with no edit preflight needs --question, and then keeps the reference with no picture lines", async () => {
    const stored = `Which route is open now?\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`;
    const refused = editDispatch(stored);

    const failure = await refusal(
      run("dispatch_edit_ask", { ask: ASK_ID, images: null }, refused.fetchImpl)
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    expect(refused.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2"]);
    expect(refused.patched).toEqual([]);

    const server = editDispatch(stored);
    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, question: REWORDED, images: null },
      server.fetchImpl
    );

    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2", `PATCH ${ASK_ROUTE}`]);
    expect(server.patched).toMatchObject([{ question: `${REWORDED}\n\nRef: ${OLD_REF}` }]);
  });

  test.each([
    ["--image", (): string[] | null => [file("south.png", PNG)]],
    ["--clear-images", (): string[] | null => null],
  ] as const)("an ask block refuses %s before any upload", async (_, images) => {
    const server = editDispatch("Which route is open now?", {
      listed: [EDIT_PREFLIGHT_ROUTE],
      fields: {
        block_id: "route-choice",
        block_artifact: { id: "source-document", primary: true, slug: "spec" },
      },
    });

    const failure = await refusal(
      run("dispatch_edit_ask", { ask: ASK_ID, images: images() }, server.fetchImpl)
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    expect((failure as ToolInputError).problems[0]).toStartWith("ASK_BLOCK_TEXT:");
    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`]);
    expect(server.uploads).toEqual([]);
  });

  test("edit-ask --image's dry run on a server with the edit preflight sends the preflight and uploads nothing", async () => {
    const server = editDispatch(`Which route is open now?\n\n${NORTH_LINE}`, {
      listed: [EDIT_PREFLIGHT_ROUTE],
    });

    const verdict = await dryRun(
      "dispatch_edit_ask",
      { ask: ASK_ID, images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(verdict).toEqual({ kind: "passed" });
    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2", `POST ${EDIT_PREFLIGHT}`]);
    expect(server.posted).toMatchObject([{ uploads: [{ name: "south.png" }] }]);
    expect(server.uploads).toEqual([]);
    expect(server.patched).toEqual([]);
  });

  test("edit-ask --clear-images's dry run on a server with the edit preflight sends the preflight with an empty pictures list", async () => {
    const server = editDispatch(`Which route is open now?\n\n${NORTH_LINE}`, {
      listed: [EDIT_PREFLIGHT_ROUTE],
    });

    const verdict = await dryRun(
      "dispatch_edit_ask",
      { ask: ASK_ID, images: null },
      server.fetchImpl
    );

    expect(verdict).toEqual({ kind: "passed" });
    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2", `POST ${EDIT_PREFLIGHT}`]);
    expect(server.posted).toHaveLength(1);
    expect(server.posted[0]?.pictures).toEqual([]);
    expect(server.posted[0]).not.toHaveProperty("uploads");
    expect(server.patched).toEqual([]);
  });

  test("an edit-ask --image dry run on a server with no edit preflight is refused without --question and checks the wording with it", async () => {
    const stored = `Which route is open now?\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`;
    const refused = editDispatch(stored);

    const refusedVerdict = await dryRun(
      "dispatch_edit_ask",
      { ask: ASK_ID, images: [file("south.png", PNG)] },
      refused.fetchImpl
    );

    expect(refusedVerdict.kind).toBe("refused");
    expect(refusedVerdict.kind === "refused" ? refusedVerdict.refusal : undefined).toBeInstanceOf(
      ToolInputError
    );

    const server = editDispatch(stored);
    const verdict = await dryRun(
      "dispatch_edit_ask",
      { ask: ASK_ID, question: REWORDED, images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(verdict).toEqual({ kind: "passed" });
    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, "GET /api/v2", `GET ${ISSUE_UPLOADS}`]);
    expect([...refused.uploads, ...server.uploads]).toEqual([]);
    expect([...refused.patched, ...server.patched]).toEqual([]);
  });

  test("edit-ask with neither picture flag sends no pictures member and keeps the stored picture lines", async () => {
    const server = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`, {
      listed: [EDIT_PREFLIGHT_ROUTE],
    });

    await run("dispatch_edit_ask", { ask: ASK_ID, question: REWORDED }, server.fetchImpl);

    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, `PATCH ${ASK_ROUTE}`]);
    expect(server.patched).toHaveLength(1);
    expect(server.patched[0]).not.toHaveProperty("pictures");
    expect(server.patched[0]?.question).toBe(`${REWORDED}\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`);
  });

  test("edit-ask of a standalone ask at a named delete count still carries its stored reference and picture lines", async () => {
    // An older server takes a count on a standalone ask and stores the new wording whole.
    const server = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`);

    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, question: REWORDED, delete_count: 0 },
      server.fetchImpl
    );

    expect(server.requests).toEqual([`GET ${ASK_ROUTE}`, `PATCH ${ASK_ROUTE}`]);
    expect(server.patched).toMatchObject([
      { question: `${REWORDED}\n\nRef: ${OLD_REF}\n\n${NORTH_LINE}`, delete_count: 0 },
    ]);
  });

  test("an edit Dispatch refuses after the uploads names each picture version it stored", async () => {
    const server = editDispatch("Which route is open now?", {
      listed: [EDIT_PREFLIGHT_ROUTE],
      patch: json({ code: "ISSUE_CLOSED", error: "The issue closed." }, 409),
    });

    const error = await refusal(
      run(
        "dispatch_edit_ask",
        { ask: ASK_ID, images: [file("ridge-north.png", PNG), file("ridge-south.png", PNG)] },
        server.fetchImpl
      )
    );

    expect(server.uploads.map(({ name }) => name)).toEqual(["ridge-north.png", "ridge-south.png"]);
    expect(server.patched).toHaveLength(1);
    expect(error).toMatchObject({ status: 409, code: "ISSUE_CLOSED" });
    expect(error.message).toContain("dispatch://DSP-41/artifact/ridge-north-png@v1");
    expect(error.message).toContain("dispatch://DSP-41/artifact/ridge-south-png@v1");
  });

  // Dispatch, an older server or a current one, refuses these options only after the CLI has
  // uploaded the pictures, which then stay; an older server's dry run asks it nothing about them.
  // Each refusal carries the code the server would answer with.
  test.each([
    ["two labels the same", [{ label: "Yes" }, { label: "Yes" }], "INVALID_ASK:"],
    [
      "two labels the same once Go's strings.TrimSpace trims them",
      [{ label: "Yes" }, { label: "\u3000Yes\t" }],
      "INVALID_ASK:",
    ],
    [
      "two labels the same once their line endings are LF",
      [{ label: "Go\r\nnow" }, { label: "Go\nnow" }],
      "INVALID_ASK:",
    ],
    [
      "a label that is blank once trimmed",
      [{ label: "Yes" }, { label: " \u00a0" }],
      "INVALID_ASK:",
    ],
    [
      "two labels the same once Go's JSON decoder reads a lone surrogate as U+FFFD",
      [{ label: "\ud800" }, { label: "\ufffd" }],
      "INVALID_ASK:",
    ],
    [
      "more options than Dispatch takes",
      Array.from({ length: DISPATCH_ASK_OPTIONS_MAX + 1 }, (_, index) => ({
        label: `Route ${index + 1}`,
      })),
      "CAP_EXCEEDED:",
    ],
  ] as const)(
    "an ask or an edit with pictures and %s is refused before any request, in the call and in its dry run",
    async (_name, options, code) => {
      const asked = askDispatch([]);
      const edited = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`);
      const ask = {
        issue: "DSP-41",
        question: "Which ridge?",
        options: [...options],
        images: [file("ridge.png", PNG)],
      };
      const edit = {
        ask: ASK_ID,
        question: REWORDED,
        options: [...options],
        images: [file("south.png", PNG)],
      };

      const refused = [
        await refusal(run("dispatch_ask", ask, asked.fetchImpl)),
        await refusal(run("dispatch_edit_ask", edit, edited.fetchImpl)),
      ];
      const checked = [
        await checkCall("dispatch_ask", ask),
        await checkCall("dispatch_edit_ask", edit),
      ];

      for (const failure of refused) {
        expect(failure).toBeInstanceOf(ToolInputError);
        expect((failure as ToolInputError).problems).toHaveLength(1);
        expect((failure as ToolInputError).problems[0]).toStartWith(code);
      }
      for (const { problems } of checked) {
        expect(problems).toHaveLength(1);
        expect(problems[0]).toStartWith(code);
      }
      expect([...asked.requests, ...edited.requests]).toEqual([]);
    }
  );

  // Dispatch refuses a NUL character in any string of the body as it reads it, after the CLI has
  // uploaded the pictures; the refusal names the field.
  test.each([
    [
      "an option's label",
      { options: [{ label: "Ye\u0000s" }, { label: "No" }] },
      "options[0].label",
    ],
    [
      "an option's description",
      { options: [{ label: "Yes", description: "Use\u0000it" }, { label: "No" }] },
      "options[0].description",
    ],
    ["the question", { question: "Which\u0000ridge?" }, "question"],
  ] as const)(
    "an ask or an edit with pictures and a NUL character in %s is refused before any request",
    async (_name, text, field) => {
      const asked = askDispatch([]);
      const edited = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`);
      const ask = {
        issue: "DSP-41",
        question: "Which ridge?",
        images: [file("ridge.png", PNG)],
        ...text,
      };
      const edit = { ask: ASK_ID, question: REWORDED, images: [file("south.png", PNG)], ...text };

      const refused = [
        await refusal(run("dispatch_ask", ask, asked.fetchImpl)),
        await refusal(run("dispatch_edit_ask", edit, edited.fetchImpl)),
      ];
      const checked = [
        await checkCall("dispatch_ask", ask),
        await checkCall("dispatch_edit_ask", edit),
      ];

      const names = (problem: string) =>
        problem.startsWith("NUL_CHARACTER:") && problem.includes(field);
      for (const failure of refused) {
        expect(failure).toBeInstanceOf(ToolInputError);
        expect((failure as ToolInputError).problems.filter(names)).toHaveLength(1);
      }
      for (const { problems } of checked) expect(problems.filter(names)).toHaveLength(1);
      expect([...asked.requests, ...edited.requests]).toEqual([]);
    }
  );

  // Dispatch trims an upload's name and refuses one left with none, after it has stored the
  // pictures before it.
  test("an ask or an edit whose second picture's file name is only a space is refused before any request, in the call and in its dry run", async () => {
    const asked = askDispatch([]);
    const edited = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`);
    const blank = file(" ", PNG);
    const images = [file("ridge.png", PNG), blank];
    const ask = { issue: "DSP-41", question: "Which ridge?", images };
    const edit = { ask: ASK_ID, question: REWORDED, images };

    const refused = [
      await refusal(run("dispatch_ask", ask, asked.fetchImpl)),
      await refusal(run("dispatch_edit_ask", edit, edited.fetchImpl)),
    ];
    const checked = [
      await checkCall("dispatch_ask", ask),
      await checkCall("dispatch_edit_ask", edit),
    ];

    for (const failure of refused) {
      expect(failure).toBeInstanceOf(ToolInputError);
      expect((failure as ToolInputError).problems).toHaveLength(1);
      expect((failure as ToolInputError).problems[0]).toContain(blank);
    }
    for (const { problems } of checked) {
      expect(problems).toHaveLength(1);
      expect(problems[0]).toContain(blank);
    }
    expect([...asked.requests, ...edited.requests]).toEqual([]);
  });

  // A server with no ask preflight places each upload only as it stores it, and refuses some
  // places after it has stored the pictures before (core/artifacts.go uploadDestinationOf). The
  // CLI finds them in the artifact list it reads to project the addresses.
  const held = (fields: Record<string, unknown>) => ({
    id: `artifact-${fields.slug}`,
    issue_key: "DSP-41",
    project: "DSP",
    session_id: null,
    primary: false,
    created_by: { kind: "session", id: session },
    created_at: "2026-12-01T00:00:00Z",
    versions: [{ number: 1 }],
    ...fields,
  });
  test.each([
    ["a new name whose slug is the retired decisions document's", "decisions.md", []],
    ["a new name whose slug is the issue's plan document's", "plan.md", []],
    [
      "the name of the issue's Verification document",
      "verification.md",
      [
        held({
          name: "verification.md",
          slug: "verification-md",
          kind: "doc",
          role: "verification",
        }),
      ],
    ],
    [
      "the name of a file that is not a picture",
      "south.png",
      [held({ name: "south.png", slug: "south-png", kind: "file" })],
    ],
    [
      "the name of a deleted picture",
      "south.png",
      [
        held({
          name: "south.png",
          slug: "south-png",
          kind: "image",
          deleted_at: "2026-12-02T00:00:00Z",
          deleted_by: { kind: "session", id: session },
        }),
      ],
    ],
  ] as const)(
    "on a server with no preflight, an ask or an edit whose second picture takes %s is refused before any upload, in the call and in its dry run",
    async (_name, name, artifacts) => {
      const options = { held: [...artifacts] };
      const second = file(name, PNG);
      const images = [file("north.png", PNG), second];
      const ask = { issue: "DSP-41", question: "Which ridge?", images };
      const edit = { ask: ASK_ID, question: REWORDED, images };
      const servers = [
        askDispatch([], options),
        editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`, options),
        askDispatch([], options),
        editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`, options),
      ] as const;

      const refused = [
        await refusal(run("dispatch_ask", ask, servers[0].fetchImpl)),
        await refusal(run("dispatch_edit_ask", edit, servers[1].fetchImpl)),
      ];
      const verdicts = [
        await dryRun("dispatch_ask", ask, servers[2].fetchImpl),
        await dryRun("dispatch_edit_ask", edit, servers[3].fetchImpl),
      ];

      for (const failure of [
        ...refused,
        ...verdicts.map((verdict) => (verdict.kind === "refused" ? verdict.refusal : verdict)),
      ]) {
        expect(failure).toBeInstanceOf(ToolInputError);
        expect((failure as ToolInputError).problems).toHaveLength(1);
        expect((failure as ToolInputError).problems[0]).toContain(second);
      }
      for (const server of servers) {
        expect(server.requests).toContain(`GET ${ISSUE_UPLOADS}`);
        expect(server.uploads).toEqual([]);
        expect([...server.posted, ...server.patched]).toEqual([]);
      }
    }
  );

  test("on a server with no preflight, a picture under the name of a picture the issue holds uploads as its next version", async () => {
    const server = askDispatch([], {
      held: [held({ name: "south.png", slug: "south-png", kind: "image" })],
      slug: () => "south-png",
    });

    await run(
      "dispatch_ask",
      { issue: "DSP-41", question: "Which ridge?", images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(server.uploads.map(({ name }) => name)).toEqual(["south.png"]);
    expect(server.posted).toHaveLength(1);
  });

  test("options an older server takes, one label holding ': ', pass the check and the pictures upload", async () => {
    const server = askDispatch([]);
    const options = [{ label: "Yes" }, { label: "Yes, after dusk: the north route" }];

    await run(
      "dispatch_ask",
      { issue: "DSP-41", question: "Which ridge?", options, images: [file("ridge.png", PNG)] },
      server.fetchImpl
    );

    expect(server.uploads.map(({ name }) => name)).toEqual(["ridge.png"]);
    expect(server.posted).toMatchObject([{ options }]);
  });

  test("the option count is the server's: as many options as Dispatch takes pass the check", () => {
    const options = Array.from({ length: DISPATCH_ASK_OPTIONS_MAX }, (_, index) => ({
      label: `Route ${index + 1}`,
    }));

    expect(askOptionsProblem(options)).toBeUndefined();
  });

  test("on a server with no create preflight, pictures after wording that ends inside a fenced code block come after a closing fence", async () => {
    const server = askDispatch([]);
    const question = "Which output?\n\n~~~text\nvalue";

    await run(
      "dispatch_ask",
      { issue: "DSP-41", question, images: [file("ridge.png", PNG)] },
      server.fetchImpl
    );

    expect(server.posted).toMatchObject([
      { question: `${question}\n~~~\n\n![ridge.png](dispatch://DSP-41/artifact/ridge-png@v1)` },
    ]);
  });

  test("on a server with no create preflight, wording whose lines end in lone carriage returns gets the closing fence that the line feeds Dispatch stores them as need", async () => {
    const server = askDispatch([]);
    const question = "Which output?\r\r~~~sh\rvalue";

    await run(
      "dispatch_ask",
      { issue: "DSP-41", question, images: [file("ridge.png", PNG)] },
      server.fetchImpl
    );

    expect(server.posted).toMatchObject([
      { question: `${question}\n~~~\n\n![ridge.png](dispatch://DSP-41/artifact/ridge-png@v1)` },
    ]);
  });

  test("on a server with no edit preflight, the reference footer after wording that ends inside a fenced code block comes after a closing fence, and the pictures after it", async () => {
    const server = editDispatch(`Which route is open now?\n\nRef: ${OLD_REF}`);
    const question = "Which output?\n\n````\nvalue\n";

    await run(
      "dispatch_edit_ask",
      { ask: ASK_ID, question, images: [file("south.png", PNG)] },
      server.fetchImpl
    );

    expect(server.patched).toMatchObject([
      {
        question: `${question}\`\`\`\`\n\nRef: ${OLD_REF}\n\n![south.png](dispatch://DSP-41/artifact/south-png@v1)`,
        authored_question: question,
      },
    ]);
  });
});

// The closing fence the CLI writes before what Dispatch adds after an ask's wording is the one the
// server's fenceCloser gives: the LF rows are the ones of the server's
// TestTheWordingComesBackFromWhatDispatchRendered whose wording ends in a code block, a fence or a
// container. The server renders wording only after it has turned each CR LF and lone CR into LF,
// so the CR rows expect the closer of their LF twin.
describe("the closing fence before what Dispatch adds after an ask's wording", () => {
  test.each([
    ["a fenced code block", "Which output?\n\n~~~text\nvalue", "\n~~~"],
    [
      "a fenced code block, the wording ending with a line break",
      "Which output?\n\n````\nvalue\n",
      "````",
    ],
    ["a fenced code block opened past three spaces", "Which output?\n\n   ```sh\nvalue", "\n```"],
    ["a fenced code block in a list item", "Which output?\n\n- ```\n  value", ""],
    ["a fenced code block in a quote", "Which output?\n\n> ```\n> value", ""],
    ["an indented code block", "Which output?\n\n    ```\n    value", ""],
    ["spaces that end an indented code block", "Which output?\n\n    value  ", ""],
    ["a closed fenced code block", "Which output?\n\n```\nvalue\n```", ""],
    [
      "a fenced code block whose lines end in lone carriage returns, which Dispatch stores as line feeds",
      "Which output?\r\r~~~sh\rvalue",
      "\n~~~",
    ],
    [
      "a fenced code block whose lines end in CR LF, the wording ending with one",
      "Which output?\r\n\r\n```\r\nvalue\r\n",
      "```",
    ],
    ["a lone carriage return in a line, which ends it", "Which output?\r```", "\n```"],
    ["no code", "Which way?", ""],
  ] as const)("%s", (_name, wording, closer) => {
    expect(fenceCloser(wording)).toBe(closer);
  });
});

interface ImageArtifact {
  readonly id: string;
  readonly issue_key: null;
  readonly project: string;
  readonly session_id: string;
  readonly slug: string;
  readonly name: string;
  readonly kind: "image";
  readonly versions: readonly {
    readonly number: 1;
    readonly mime: string;
    readonly size: number;
  }[];
}

function image(id: string, name: string, size: number, mime = "image/png"): ImageArtifact {
  return {
    id,
    issue_key: null,
    project: "",
    session_id: session,
    slug: name.replace(".", "-"),
    name,
    kind: "image",
    versions: [{ number: 1, mime, size }],
  };
}

function pictureServer(
  artifacts: readonly ImageArtifact[],
  bytes: Readonly<Record<string, Uint8Array<ArrayBuffer>>>,
  extra: (pathname: string) => Response | undefined = () => undefined
) {
  const requests: string[] = [];
  const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
    const { pathname } = new URL(String(url));
    requests.push(pathname);
    const answered = extra(pathname);
    if (answered !== undefined) return answered;
    const slug = pathname.match(/^\/api\/v1\/agents\/[^/]+\/artifacts\/([^/]+)$/)?.[1];
    const artifact = artifacts.find((candidate) => candidate.slug === slug);
    if (artifact !== undefined) return json(artifact);
    const version = pathname.match(/^\/api\/v1\/artifacts\/([^/]+)\/versions\/1$/)?.[1];
    const served = version === undefined ? undefined : bytes[version];
    if (served !== undefined) {
      return new Response(served, { headers: { "Content-Type": "image/png" } });
    }
    throw new Error(`unexpected request: ${pathname}`);
  };
  return { requests, fetchImpl: fetchImpl as typeof fetch };
}

function png(size: number): Uint8Array<ArrayBuffer> {
  const bytes = new Uint8Array(size);
  bytes.set(PNG);
  return bytes;
}

const base64 = (bytes: Uint8Array) => Buffer.from(bytes).toString("base64");

describe("reading pictures", () => {
  test("dispatch_doc_read returns a conversation's picture as an image block with its name, type, size, version and address", async () => {
    const bytes = png(64);
    const server = pictureServer([image("pic-1", "shot.png", 64)], { "pic-1": bytes });
    const address = `dispatch://agent/${session}/artifact/shot-png@v1`;

    const result = await run("dispatch_doc_read", { ref: address }, server.fetchImpl);

    expect(result).toEqual({
      text: `Picture shot.png: image/png, version 1, 64 bytes.\n- image 1: ${address} (shot.png, image/png, 64 bytes)`,
      details: { session, artifact: "shot-png" },
      images: [{ data: base64(bytes), mimeType: "image/png" }],
    });
    expect(shownPictureAddresses([result.text])).toEqual([address]);
    expect(server.requests).toEqual([
      `/api/v1/agents/${session}/artifacts/shot-png`,
      "/api/v1/artifacts/pic-1/versions/1",
    ]);
  });

  test("dispatch_doc_read describes a picture over 3,750,000 bytes (5 MB of base64) without fetching its bytes", async () => {
    const server = pictureServer([image("pic-2", "big.png", 5 * MiB + 1)], {});

    const result = await run(
      "dispatch_doc_read",
      { ref: `dispatch://agent/${session}/artifact/big-png@v1` },
      server.fetchImpl
    );

    expect(result.images).toBeUndefined();
    expect(result.text).toBe(
      "big.png is 5,242,881 bytes, over the 3,750,000 bytes (5 MB of base64) a model is shown, so " +
        "dispatch doc-read cannot show this uploaded image/png picture (version 1). " +
        "GET /api/v1/artifacts/pic-2/versions/1 serves its bytes."
    );
    expect(server.requests).toEqual([`/api/v1/agents/${session}/artifacts/big-png`]);
  });

  test("dispatch_doc_read names no issue or project beside a conversation's picture", async () => {
    const failure = await refusal(
      run(
        "dispatch_doc_read",
        { issue: "DSP-41", ref: `dispatch://agent/${session}/artifact/shot-png@v1` },
        dispatch().fetchImpl
      )
    );
    expect((failure as ToolInputError).problems).toContain(
      "a dispatch://agent/... ref names its upload alone: name no issue, project, or artifact with it"
    );
  });

  const conversationId = "6f1f4bb8-8d3c-4a35-9a0e-3b9e7c1d2f40";

  function conversation(pictures: readonly (readonly string[])[]) {
    const at = (minute: number) => `2026-10-04T10:0${minute}:00Z`;
    const entry = (index: number) => ({
      id: `message-${index + 1}`,
      issue_key: null,
      author: { kind: "user", id: "sami" },
      body: `Note ${index + 1}.\n\n${(pictures[index] ?? []).map((slug) => `![${slug}](dispatch://agent/${session}/artifact/${slug}@v1)`).join("\n")}`,
      created_at: at(index),
    });
    return {
      message: entry(0),
      replies: pictures.slice(1).map((_, index) => entry(index + 1)),
    };
  }

  test("dispatch_read shows a conversation's pictures newest first, eight at most, and names the rest", async () => {
    const slugs = Array.from({ length: 10 }, (_, index) => `p${index}-png`);
    const artifacts = slugs.map((slug, index) => ({
      ...image(`pic-${index}`, `p${index}.png`, 16),
      slug,
    }));
    const bytes = Object.fromEntries(artifacts.map((artifact) => [artifact.id, png(16)]));
    const thread = conversation([["p0-png", "p1-png"], ...slugs.slice(2).map((slug) => [slug])]);
    const server = pictureServer(artifacts, bytes, (pathname) =>
      pathname === `/api/v1/messages/${conversationId}` ? json(thread) : undefined
    );

    const result = await run("dispatch_read", { message: conversationId }, server.fetchImpl);

    expect(result.images).toHaveLength(8);
    const pictureLines = result.text.split("\n").filter((line) => line.startsWith("- "));
    expect(pictureLines.slice(-10)).toEqual([
      ...[9, 8, 7, 6, 5, 4, 3, 2].map(
        (index, shown) =>
          `- image ${shown + 1}: dispatch://agent/${session}/artifact/p${index}-png@v1 (p${index}.png, image/png, 16 bytes)`
      ),
      `- not shown: dispatch://agent/${session}/artifact/p0-png@v1 (past this read's 8 pictures; dispatch doc-read shows it)`,
      `- not shown: dispatch://agent/${session}/artifact/p1-png@v1 (past this read's 8 pictures; dispatch doc-read shows it)`,
    ]);
    expect(server.requests.filter((pathname) => pathname.includes("p0-png"))).toEqual([]);
  });

  test("dispatch_read keeps to 10 MiB of pictures and describes one over 3,750,000 bytes, fetching neither", async () => {
    const artifacts = [
      { ...image("a", "a.png", 3_600_000), slug: "a-png" },
      { ...image("b", "b.png", 3_600_000), slug: "b-png" },
      { ...image("c", "c.png", 3_600_000), slug: "c-png" },
      { ...image("d", "d.png", 5 * MiB + 1), slug: "d-png" },
      { ...image("e", "e.svg", 900, "image/svg+xml"), slug: "e-svg" },
    ];
    const bytes = { a: png(3_600_000), b: png(3_600_000), c: png(3_600_000) };
    const thread = conversation([["e-svg"], ["d-png"], ["c-png"], ["b-png"], ["a-png"]]);
    const server = pictureServer(artifacts, bytes, (pathname) =>
      pathname === `/api/v1/messages/${conversationId}` ? json(thread) : undefined
    );

    const result = await run("dispatch_read", { message: conversationId }, server.fetchImpl);

    expect(result.images?.map((shown) => shown.data.length)).toEqual([
      base64(bytes.a).length,
      base64(bytes.b).length,
    ]);
    expect(result.text).toContain(
      [
        "Pictures:",
        `- image 1: dispatch://agent/${session}/artifact/a-png@v1 (a.png, image/png, 3,600,000 bytes)`,
        `- image 2: dispatch://agent/${session}/artifact/b-png@v1 (b.png, image/png, 3,600,000 bytes)`,
        `- not shown: dispatch://agent/${session}/artifact/c-png@v1 (past this read's 10 MiB of pictures; dispatch doc-read shows it)`,
        `- not shown: dispatch://agent/${session}/artifact/d-png@v1 (d.png is 5,242,881 bytes, over the 3,750,000 bytes (5 MB of base64) a model is shown)`,
        `- not shown: dispatch://agent/${session}/artifact/e-svg@v1 (e.svg is image/svg+xml, not a PNG, JPEG, GIF or WebP a model is shown)`,
      ].join("\n")
    );
    expect(server.requests).not.toContain("/api/v1/artifacts/c/versions/1");
    expect(server.requests).not.toContain("/api/v1/artifacts/d/versions/1");
  });

  test("dispatch_read with no pictures has no Pictures section and no images", async () => {
    const thread = conversation([[]]);
    const server = pictureServer([], {}, (pathname) =>
      pathname === `/api/v1/messages/${conversationId}` ? json(thread) : undefined
    );
    const result = await run("dispatch_read", { message: conversationId }, server.fetchImpl);
    expect(result.images).toBeUndefined();
    expect(result.text).not.toContain("Pictures:");
  });

  test("dispatch_read of a comment shows the issue picture its body pins, at that version, before the graph", async () => {
    const comment = "0b6e0f4e-4e2c-4d55-9a7e-0e9b3a4c1d22";
    const bytes = png(32);
    const requests: string[] = [];
    const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
      const { pathname } = new URL(String(url));
      requests.push(pathname);
      if (pathname === `/api/v1/comments/${comment}`) {
        return json({
          comment: {
            id: comment,
            issue_key: "DSP-42",
            author: { kind: "user", id: "sami" },
            body: "The second try:\n\n![chart.png](dispatch://DSP-42/artifact/chart-png@v2)",
            anchor: null,
            created_at: "2026-10-04T10:00:00Z",
          },
          replies: [],
        });
      }
      if (pathname === "/api/v1/issues/DSP-42/artifacts/chart-png") {
        return json({
          id: "chart-1",
          issue_key: "DSP-42",
          project: "DSP",
          slug: "chart-png",
          name: "chart.png",
          kind: "image",
          versions: [
            { number: 1, mime: "image/png", size: 99 },
            { number: 2, mime: "image/png", size: 32 },
          ],
        });
      }
      if (pathname === "/api/v1/artifacts/chart-1/versions/2") {
        return new Response(bytes, { headers: { "Content-Type": "image/png" } });
      }
      if (pathname === "/api/v1/references") return json({ code: "NOT_FOUND", error: "no" }, 404);
      throw new Error(`unexpected request: ${pathname}`);
    };

    const result = await run(
      "dispatch_read",
      { ref: `dispatch://DSP-42/comment/${comment}` },
      fetchImpl as typeof fetch
    );

    expect(result.images).toEqual([{ data: base64(bytes), mimeType: "image/png" }]);
    expect(result.text).toContain(
      "Pictures:\n- image 1: dispatch://DSP-42/artifact/chart-png@v2 (chart.png, image/png, 32 bytes)\nReferenced by:"
    );
    expect(requests).toContain("/api/v1/artifacts/chart-1/versions/2");
  });

  test("dispatch_read of a comment thread dates an edited body's picture at the edit", async () => {
    const id = (n: number) => `0b6e0f4e-4e2c-4d55-9a7e-0e9b3a4c1d2${n}`;
    const address = (n: number) => `dispatch://DSP-42/artifact/c${n}-png@v1`;
    const post = (n: number, fields: Record<string, unknown> = {}) => ({
      id: id(n),
      issue_key: "DSP-42",
      author: { kind: "user", id: "sami" },
      body: `Note ${n}.\n\n![c${n}.png](${address(n)})`,
      anchor: null,
      created_at: `2026-10-04T10:0${n}:00Z`,
      ...fields,
    });
    const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
      const { pathname } = new URL(String(url));
      if (pathname === `/api/v1/comments/${id(0)}`) {
        return json({
          comment: post(0, { edited_at: "2026-10-04T10:09:00Z" }),
          replies: [1, 2, 3, 4, 5, 6, 7, 8].map((n) => post(n)),
        });
      }
      const named = /^\/api\/v1\/issues\/DSP-42\/artifacts\/c(\d)-png$/.exec(pathname);
      if (named !== null) {
        return json({
          id: `pic-${named[1]}`,
          issue_key: "DSP-42",
          project: "DSP",
          slug: `c${named[1]}-png`,
          name: `c${named[1]}.png`,
          kind: "image",
          versions: [{ number: 1, mime: "image/png", size: 16 }],
        });
      }
      if (/^\/api\/v1\/artifacts\/pic-\d\/versions\/1$/.test(pathname)) {
        return new Response(png(16), { headers: { "Content-Type": "image/png" } });
      }
      if (pathname === "/api/v1/references") return json({ code: "NOT_FOUND", error: "no" }, 404);
      throw new Error(`unexpected request: ${pathname}`);
    };

    const result = await run(
      "dispatch_read",
      { ref: `dispatch://DSP-42/comment/${id(0)}` },
      fetchImpl as typeof fetch,
      randomUUID()
    );

    const pictureLines = result.text
      .split("\n")
      .filter((line) => line.startsWith("- image ") || line.startsWith("- not shown:"));
    expect(pictureLines).toEqual([
      `- image 1: ${address(0)} (c0.png, image/png, 16 bytes)`,
      ...[8, 7, 6, 5, 4, 3, 2].map(
        (n, index) => `- image ${index + 2}: ${address(n)} (c${n}.png, image/png, 16 bytes)`
      ),
      `- not shown: ${address(1)} (past this read's 8 pictures; dispatch doc-read shows it)`,
    ]);
  });

  test("dispatch_read of an issue's log shows the pictures every kind of text in it embeds, newest first", async () => {
    const address = (n: number) => `dispatch://DSP-41/artifact/p${n}-png@v1`;
    const shows = (n: number) => `Number ${n}:\n\n![p${n}.png](${address(n)})`;
    const event = (seq: number, type: string, payload: Record<string, unknown>) => ({
      seq,
      type,
      actor: { kind: "user", id: "sami" },
      created_at: `2026-10-04T10:0${seq}:00Z`,
      payload,
    });
    const events = [
      event(1, "message.created", { body: shows(1) }),
      event(2, "comment.created", { body: shows(2) }),
      event(3, "comment.answered", { body: shows(3) }),
      event(4, "ask.opened", { question: shows(4) }),
      event(5, "ask.answered", { question: "Which?", answer: { selected: [], text: shows(5) } }),
      event(6, "ask.resolved", {
        question: "Which other?",
        resolution: { kind: "resolved", reason: shows(6) },
      }),
      event(7, "message.answered", { body: shows(7) }),
    ];
    const bytes = png(16);
    const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
      const { pathname } = new URL(String(url));
      if (pathname === "/api/v1/issues/DSP-41") {
        return json({
          key: "DSP-41",
          title: "Pictures",
          status: "in_progress",
          route: null,
          open_asks: [],
          children: [],
          last_seq: events.length,
        });
      }
      if (pathname === "/api/v1/issues/DSP-41/events") return json(events);
      const slug = pathname.match(/^\/api\/v1\/issues\/DSP-41\/artifacts\/(p\d-png)$/)?.[1];
      if (slug !== undefined) {
        return json({
          id: slug,
          issue_key: "DSP-41",
          project: "DSP",
          slug,
          name: slug.replace("-png", ".png"),
          kind: "image",
          versions: [{ number: 1, mime: "image/png", size: bytes.length }],
        });
      }
      if (/^\/api\/v1\/artifacts\/p\d-png\/versions\/1$/.test(pathname)) {
        return new Response(bytes, { headers: { "Content-Type": "image/png" } });
      }
      throw new Error(`unexpected request: ${pathname}`);
    };

    const result = await run(
      "dispatch_read",
      { ref: "dispatch://DSP-41/log" },
      fetchImpl as typeof fetch
    );

    const shown = result.text
      .split("\n")
      .filter((line) => line.startsWith("- image "))
      .map((line) => line.split(" ")[3]);
    expect(shown).toEqual([7, 6, 5, 4, 3, 2, 1].map(address));
    expect(result.images).toHaveLength(7);
  });

  test("dispatch_read of an issue's log shows no picture of a deleted comment or message", async () => {
    const id = (n: number) => `0b6e0f4e-4e2c-4d55-9a7e-0e9b3a4c1d3${n}`;
    const address = (name: string) => `dispatch://DSP-41/artifact/${name}-png@v1`;
    const shows = (name: string) => `See ${name}:\n\n![${name}.png](${address(name)})`;
    const deletion = {
      deleted_at: "2026-10-04T11:00:00Z",
      deleted_by: { kind: "user", id: "sami" },
    };
    const event = (seq: number, type: string, payload: Record<string, unknown>) => ({
      id: seq,
      seq,
      issue_key: "DSP-41",
      type,
      actor: { kind: "user", id: "sami" },
      created_at: `2026-10-04T10:0${seq}:00Z`,
      payload,
    });
    const events = [
      event(1, "comment.created", { id: id(1), ...deletion }),
      event(2, "message.created", { id: id(2), ...deletion }),
      event(3, "comment.created", { id: id(3), body: shows("cut-comment"), body_truncated: true }),
      event(4, "message.created", { id: id(4), body: shows("cut-message"), body_truncated: true }),
      event(5, "comment.created", { id: id(5), body: shows("kept-comment") }),
      event(6, "message.created", { id: id(6), body: shows("kept-message") }),
      event(7, "comment.deleted", { id: id(1), ...deletion }),
      event(8, "message.deleted", { id: id(2), ...deletion }),
    ];
    const deleted = (n: number) => ({
      id: id(n),
      issue_key: "DSP-41",
      author: { kind: "user", id: "sami" },
      body: "",
      created_at: `2026-10-04T10:0${n}:00Z`,
      ...deletion,
    });
    const bytes = png(16);
    const requests: string[] = [];
    const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
      const { pathname } = new URL(String(url));
      requests.push(pathname);
      if (pathname === "/api/v1/issues/DSP-41") {
        return json({
          key: "DSP-41",
          title: "Pictures",
          status: "in_progress",
          route: null,
          open_asks: [],
          children: [],
          last_seq: events.length,
        });
      }
      if (pathname === "/api/v1/issues/DSP-41/events") return json(events);
      if (pathname === `/api/v1/comments/${id(3)}`) {
        return json({ comment: { ...deleted(3), anchor: null }, replies: [] });
      }
      if (pathname === `/api/v1/issues/DSP-41/messages/${id(4)}`) {
        return json({ message: deleted(4), replies: [] });
      }
      const slug = pathname.match(/^\/api\/v1\/issues\/DSP-41\/artifacts\/([a-z-]+-png)$/)?.[1];
      if (slug !== undefined) {
        return json({
          id: slug,
          issue_key: "DSP-41",
          project: "DSP",
          slug,
          name: slug.replace("-png", ".png"),
          kind: "image",
          versions: [{ number: 1, mime: "image/png", size: bytes.length }],
        });
      }
      if (/^\/api\/v1\/artifacts\/[a-z-]+-png\/versions\/1$/.test(pathname)) {
        return new Response(bytes, { headers: { "Content-Type": "image/png" } });
      }
      throw new Error(`unexpected request: ${pathname}`);
    };

    const result = await run(
      "dispatch_read",
      { ref: "dispatch://DSP-41/log" },
      fetchImpl as typeof fetch,
      randomUUID()
    );

    const pictureLines = result.text
      .split("\n")
      .filter((line) => line.startsWith("- image ") || line.startsWith("- not shown:"));
    expect(pictureLines).toEqual([
      `- image 1: ${address("kept-message")} (kept-message.png, image/png, 16 bytes)`,
      `- image 2: ${address("kept-comment")} (kept-comment.png, image/png, 16 bytes)`,
    ]);
    expect(result.images).toHaveLength(2);
    expect(requests).toContain(`/api/v1/comments/${id(3)}`);
    expect(requests).toContain(`/api/v1/issues/DSP-41/messages/${id(4)}`);
    expect(requests.filter((pathname) => pathname.includes("/artifacts")).sort()).toEqual([
      "/api/v1/artifacts/kept-comment-png/versions/1",
      "/api/v1/artifacts/kept-message-png/versions/1",
      "/api/v1/issues/DSP-41/artifacts/kept-comment-png",
      "/api/v1/issues/DSP-41/artifacts/kept-message-png",
    ]);
  });

  test("dispatch_doc_read refuses an agent ref whose session id holds a bracket or a backtick", async () => {
    for (const ref of [
      "dispatch://agent/abc[1]/artifact/shot-png@v1",
      "dispatch://agent/abc`x/artifact/shot-png@v1",
    ]) {
      const server = dispatch();
      const failure = await refusal(run("dispatch_doc_read", { ref }, server.fetchImpl));
      expect(failure).toBeInstanceOf(ToolInputError);
      expect(
        (failure as ToolInputError).problems.some((problem) =>
          problem.startsWith("ref must be a valid dispatch:// reference such as dispatch://KEY-1,")
        )
      ).toBe(true);
      expect(server.requests).toEqual([]);
    }
    const server = pictureServer([image("pic-1", "shot.png", 16)], { "pic-1": png(16) });
    const opened = await run(
      "dispatch_doc_read",
      { ref: `dispatch://agent/${session}/artifact/shot-png@v1` },
      server.fetchImpl
    );
    expect(opened.images).toHaveLength(1);
  });

  describe("a picture is shown to a session once", () => {
    const earlier = (address: string) =>
      `- not shown: ${address} (shown earlier this session; dispatch doc-read shows it again)`;
    const sent = (result: DispatchToolResult) =>
      (result.images ?? []).reduce((total, shown) => total + shown.data.length, 0);

    test("three reads of one issue send its eight pictures once and name them shown earlier after", async () => {
      const reader = randomUUID();
      const size = 1_200_000;
      const address = (n: number) => `dispatch://DSP-41/artifact/p${n}-png@v1`;
      const events = Array.from({ length: 8 }, (_, n) => ({
        seq: n + 1,
        type: "message.created",
        actor: { kind: "user", id: "sami" },
        created_at: `2026-10-04T10:0${n}:00Z`,
        payload: { body: `Number ${n}:\n\n![p${n}.png](${address(n)})` },
      }));
      const bytes = png(size);
      const fetched: string[] = [];
      const fetchImpl = async (url: RequestInfo | URL): Promise<Response> => {
        const { pathname } = new URL(String(url));
        if (pathname === "/api/v1/issues/DSP-41") {
          return json({
            key: "DSP-41",
            title: "Pictures",
            status: "in_progress",
            priority: null,
            assignee: null,
            claim: null,
            components: {
              mode: "inherit",
              ids: [],
              unknown: [],
              reason: null,
              inherited_from: null,
            },
            route: null,
            repo: null,
            resolved_repo: null,
            due_date: null,
            open_asks: [],
            last_seq: events.length,
            external_links: [],
            labels: [],
            advances: [],
            advances_revision: 0,
          });
        }
        if (pathname === "/api/v1/issues/DSP-41/events") return json(events);
        if (pathname === "/api/v1/issues/DSP-41/references" || pathname === "/api/v1/references") {
          return json({ code: "NOT_FOUND", error: "missing" }, 404);
        }
        const slug = pathname.match(/^\/api\/v1\/issues\/DSP-41\/artifacts\/(p\d-png)$/)?.[1];
        if (slug !== undefined) {
          return json({
            id: slug,
            issue_key: "DSP-41",
            project: "DSP",
            slug,
            name: slug.replace("-png", ".png"),
            kind: "image",
            versions: [{ number: 1, mime: "image/png", size }],
          });
        }
        if (/^\/api\/v1\/artifacts\/p\d-png\/versions\/1$/.test(pathname)) {
          fetched.push(pathname);
          return new Response(bytes, { headers: { "Content-Type": "image/png" } });
        }
        throw new Error(`unexpected request: ${pathname}`);
      };

      const reads: DispatchToolResult[] = [];
      for (let read = 0; read < 3; read++) {
        reads.push(
          await run("dispatch_read", { issue: "DSP-41" }, fetchImpl as typeof fetch, reader)
        );
      }

      const [first, ...later] = reads as [DispatchToolResult, ...DispatchToolResult[]];
      expect(first.images).toHaveLength(8);
      for (const read of later) {
        expect(read.images).toBeUndefined();
        expect(read.text).toContain(
          ["Pictures:", ...[7, 6, 5, 4, 3, 2, 1, 0].map((n) => earlier(address(n)))].join("\n")
        );
      }
      expect(reads.reduce((total, read) => total + sent(read), 0)).toBe(sent(first));
      expect(fetched).toHaveLength(8);
    });

    test("a read after dispatch_doc_read showed one of its pictures names that one and shows the rest", async () => {
      const reader = randomUUID();
      const artifacts = [0, 1, 2].map((n) => image(`pic-${n}`, `p${n}.png`, 16));
      const bytes = Object.fromEntries(artifacts.map((artifact) => [artifact.id, png(16)]));
      const server = pictureServer(artifacts, bytes, (pathname) =>
        pathname === `/api/v1/messages/${conversationId}`
          ? json(conversation([["p0-png"], ["p1-png"], ["p2-png"]]))
          : undefined
      );
      const address = (n: number) => `dispatch://agent/${session}/artifact/p${n}-png@v1`;

      const opened = await run("dispatch_doc_read", { ref: address(1) }, server.fetchImpl, reader);
      const result = await run(
        "dispatch_read",
        { message: conversationId },
        server.fetchImpl,
        reader
      );

      expect(opened.images).toHaveLength(1);
      expect(result.images).toHaveLength(2);
      expect(result.text).toContain(
        [
          "Pictures:",
          `- image 1: ${address(2)} (p2.png, image/png, 16 bytes)`,
          earlier(address(1)),
          `- image 2: ${address(0)} (p0.png, image/png, 16 bytes)`,
        ].join("\n")
      );
    });

    test("dispatch_doc_read shows a picture again that reads already withhold as shown", async () => {
      const reader = randomUUID();
      const bytes = png(16);
      const server = pictureServer(
        [image("pic-1", "shot.png", 16)],
        { "pic-1": bytes },
        (pathname) =>
          pathname === `/api/v1/messages/${conversationId}`
            ? json(conversation([["shot-png"]]))
            : undefined
      );
      const address = `dispatch://agent/${session}/artifact/shot-png@v1`;

      const first = await run(
        "dispatch_read",
        { message: conversationId },
        server.fetchImpl,
        reader
      );
      const again = await run(
        "dispatch_read",
        { message: conversationId },
        server.fetchImpl,
        reader
      );
      const opened = await run("dispatch_doc_read", { ref: address }, server.fetchImpl, reader);

      expect(first.images).toHaveLength(1);
      expect(again.images).toBeUndefined();
      expect(again.text).toContain(earlier(address));
      expect(opened.images).toEqual([{ data: base64(bytes), mimeType: "image/png" }]);
    });

    test("another session is shown a picture this session was already shown", async () => {
      const [reader, other] = [randomUUID(), randomUUID()];
      const server = pictureServer(
        [image("pic-1", "shot.png", 16)],
        { "pic-1": png(16) },
        (pathname) =>
          pathname === `/api/v1/messages/${conversationId}`
            ? json(conversation([["shot-png"]]))
            : undefined
      );
      const address = `dispatch://agent/${session}/artifact/shot-png@v1`;

      await run("dispatch_read", { message: conversationId }, server.fetchImpl, reader);
      const again = await run(
        "dispatch_read",
        { message: conversationId },
        server.fetchImpl,
        reader
      );
      const elsewhere = await run(
        "dispatch_read",
        { message: conversationId },
        server.fetchImpl,
        other
      );

      expect(again.images).toBeUndefined();
      expect(again.text).toContain(earlier(address));
      expect(elsewhere.images).toHaveLength(1);
      expect(elsewhere.text).toContain(`- image 1: ${address} (shot.png, image/png, 16 bytes)`);
    });

    test("readPictures reads the session's pictures without adding to them and returns the ones it shows", async () => {
      const artifacts = [0, 1, 2].map((n) => image(`pic-${n}`, `p${n}.png`, 16));
      const server = pictureServer(
        artifacts,
        Object.fromEntries(artifacts.map((artifact) => [artifact.id, png(16)]))
      );
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        server.fetchImpl
      );
      const address = (n: number) => `dispatch://agent/${session}/artifact/p${n}-png@v1`;
      const shown = new Set([address(1)]);

      const read = await readPictures(client, [address(2), address(1), address(0)], shown);

      expect(read.images).toHaveLength(2);
      expect(read.shown).toEqual([address(2), address(0)]);
      expect(read.lines).toContain(earlier(address(1)));
      expect([...shown]).toEqual([address(1)]);
      expect(await readPictures(client, [], shown)).toEqual({ lines: [], images: [], shown: [] });
    });

    test("a transcript's shown pictures are the addresses its picture lines start with", () => {
      const address = (n: number) => `dispatch://DSP-41/artifact/p${n}-png@v1`;
      const texts = [
        [
          "Pictures:",
          `- image 1: ${address(1)} (p1.png, image/png, 16 bytes)`,
          earlier(address(2)),
          `- not shown: ${address(3)} (past this read's 8 pictures; dispatch doc-read shows it)`,
          `- image 2: ${address(4)} (p4.png, image/png, 16 bytes)`,
        ].join("\n"),
        `envoy: card\n\nPictures:\n- image 1: ${address(1)} (p1.png, image/png, 16 bytes)`,
        `as the read said, - image 1: ${address(5)} (p5.png)`,
        "- image 1: https://example.com/p6.png (p6.png, image/png, 16 bytes)",
        "- image 1: dispatch://DSP-41/artifact/p7-png (p7.png, image/png, 16 bytes)",
      ];

      expect(shownPictureAddresses(texts)).toEqual([address(1), address(4)]);
    });

    test("the pictures of 64 sessions are kept, the session used longest ago forgotten first", () => {
      const address = "dispatch://DSP-41/artifact/kept-png@v1";
      const sessions = Array.from({ length: 66 }, () => randomUUID());
      const id = (n: number) => sessions[n] as string;
      for (let n = 0; n < 64; n++) shownPictures(id(n)).add(address);
      shownPictures(id(64)).add(address);
      shownPictures(id(1));
      shownPictures(id(65)).add(address);

      expect(shownPictures(id(1)).has(address)).toBe(true);
      expect(shownPictures(id(3)).has(address)).toBe(true);
      expect(shownPictures(id(64)).has(address)).toBe(true);
      expect(shownPictures(id(0)).size).toBe(0);
      expect(shownPictures(id(2)).size).toBe(0);
    });

    test("a session forgotten is shown its pictures again", () => {
      const [gone, kept] = [randomUUID(), randomUUID()];
      const address = "dispatch://DSP-41/artifact/forgotten-png@v1";
      shownPictures(gone).add(address);
      shownPictures(kept).add(address);

      forgetShownPictures(gone);

      expect(shownPictures(gone).size).toBe(0);
      expect(shownPictures(kept).has(address)).toBe(true);
    });
  });
});
