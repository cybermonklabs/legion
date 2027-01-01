import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Suggestions, WriteSuggestion } from "@legion/contracts";
import { settled, until } from "@legion/test-fixtures/wait";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-meaning-check-live";
const PROJECTS = ["ISSUES", "ASKS", "DOCS", "DRAFTS", "ANSWERS"] as const;

const EARLIER = "Customers receive duplicate invoices";
const SAME_IN_OTHER_WORDS = "Billing charges twice for one purchase";
const SAME_AS_A_QUESTION = "Should billing charge a card again after a timeout?";
const MEANING_HEADER = "Related items (searched by meaning and keywords):";

const DIMENSION = 1536;

interface EmbedRequest {
  readonly input_type: string;
  readonly texts: readonly string[];
}

function vectorOf(text: string): number[] {
  const vector = new Array<number>(DIMENSION).fill(0);
  vector[/invoice|billing/i.test(text) ? 0 : 1] = 1;
  return vector;
}

class HeldModel {
  #cut = Promise.withResolvers<void>();

  readonly #server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      const { input_type, texts } = (await request.json()) as EmbedRequest;
      if (input_type === "search_query") {
        request.signal.addEventListener("abort", () => this.#cut.resolve(), { once: true });
        await this.#cut.promise;
      }
      return Response.json({ embeddings: { float: texts.map(vectorOf) } });
    },
  });

  readonly url = `http://127.0.0.1:${this.#server.port}`;

  holdUntilARequestIsCut(): Promise<void> {
    this.#cut = Promise.withResolvers<void>();
    return this.#cut.promise;
  }

  answerAtOnce(): void {
    this.#cut.resolve();
  }

  async stop(): Promise<void> {
    await this.#server.stop(true);
  }
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "the related-item check by meaning, of a draft and of a write whose own search ran out of time, on a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let model: HeldModel;

    const { asMachine, asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "To be written.\n",
      directories,
    });

    async function untilEarlierIssuesAreEmbedded(): Promise<void> {
      await until("Dispatch embeds each earlier issue", async () => {
        const rows = await stack?.readDatabase<unknown[]>(
          (database) =>
            database`select 1 from embeddings
              where kind = 'issue' and strpos(text_snapshot, ${EARLIER}) > 0
                and embedding is not null`
        );
        return rows?.length === PROJECTS.length;
      });
    }

    async function untilTheQuestionFinds(
      project: string,
      own: (owner: WriteSuggestion["owner"]) => boolean
    ): Promise<void> {
      await until(`a search of ${project} finds the place of the question`, async () => {
        const { related } = await asPerson<Suggestions>(
          "POST",
          `/api/v2/projects/${project}/related-searches`,
          { text: SAME_AS_A_QUESTION, keywords_only: true }
        );
        return related?.some(({ owner }) => own(owner)) === true;
      });
    }

    async function whileTheModelIsSlow(
      command: string,
      args: readonly string[]
    ): Promise<readonly string[]> {
      const cut = model.holdUntilARequestIsCut();
      const { code, stdout, stderr } = await runAs(SESSION, command, args);
      expect({ code, stderr }, stdout).toEqual({ code: 0, stderr: "" });
      await settled("Dispatch gives up on the model within the write", cut);
      return stdout.trimEnd().split("\n");
    }

    beforeAll(async () => {
      model = new HeldModel();
      model.answerAtOnce();
      stack = await startDispatchStack({
        work: directories.stack,
        env: {
          AWS_ENDPOINT_URL_BEDROCK_RUNTIME: model.url,
          AWS_REGION: "us-east-1",
          AWS_ACCESS_KEY_ID: "stand-in",
          AWS_SECRET_ACCESS_KEY: "stand-in",
          AWS_EC2_METADATA_DISABLED: "true",
          DISPATCH_TEST_LEASE_INTERVAL: "1s",
        },
      });
      for (const key of PROJECTS) {
        await asPerson("POST", "/api/v1/projects", { key, name: `${key} project` });
        await createIssue(key, EARLIER);
      }
      await untilEarlierIssuesAreEmbedded();
    });
    afterAll(async () => {
      await stack?.stop();
      await model?.stop();
    });

    test("a new issue lists the earlier issue that says the same in other words", async () => {
      const lines = await whileTheModelIsSlow("issue", [
        "--project",
        "ISSUES",
        "--title",
        SAME_IN_OTHER_WORDS,
      ]);

      const created = /^Created (ISSUES-\d+): /.exec(lines[0] ?? "")?.[1];
      expect(created, lines.join("\n")).toBeDefined();
      expect(lines[1]).toBe(MEANING_HEADER);
      expect(lines[2]).toStartWith(`- ISSUES-1 [in_progress] ${EARLIER} → `);
      expect(lines.slice(1).join("\n")).not.toContain(`${created} [`);
    });

    test("a new question on an issue lists the earlier issue, and not the issue it is on", async () => {
      model.answerAtOnce();
      const { key } = await createIssue("ASKS", "Billing retries a card");
      await untilTheQuestionFinds("ASKS", (owner) => owner.key === key);

      const lines = await whileTheModelIsSlow("ask", [
        "--issue",
        key,
        "--question",
        SAME_AS_A_QUESTION,
      ]);

      expect(lines[0]).toEndWith(`: ${SAME_AS_A_QUESTION}`);
      expect(lines[1]).toBe(
        "Not compared with earlier answers: the comparison is switched off on this Dispatch server."
      );
      expect(lines[2]).toBe(MEANING_HEADER);
      expect(lines.join("\n")).toContain(`- ASKS-1 [in_progress] ${EARLIER} → `);
      expect(lines.join("\n")).not.toContain(`- ${key} [`);
    });

    test("a new question in a project document lists the earlier issue, and not the document it is in", async () => {
      model.answerAtOnce();
      const { artifact } = await asPerson<{ artifact: { id: string; slug: string } }>(
        "POST",
        "/api/v1/projects/DOCS/artifacts",
        { name: "billing.md", content: "# Billing\n\nHow billing asks a bank again.\n" }
      );
      await untilTheQuestionFinds("DOCS", (owner) => owner.artifact_id === artifact.id);

      const lines = await whileTheModelIsSlow("doc-edit", [
        "--project",
        "DOCS",
        "--artifact",
        artifact.slug,
        "--ops-json",
        JSON.stringify([
          {
            op: "insert",
            after: "end",
            markdown: `:::ask{urgency="med"}\n${SAME_AS_A_QUESTION}\n:::\n`,
          },
        ]),
      ]);

      expect(lines[0]).toStartWith("Applied 1 ops");
      expect(lines[1]).toStartWith("Ask block ");
      expect(lines[2]).toBe(MEANING_HEADER);
      expect(lines.join("\n")).toContain(`- DOCS-1 [in_progress] ${EARLIER} → `);
      expect(lines.join("\n")).not.toContain("- billing.md (");
    });

    test("dispatch related lists the earlier issue, then the answered question of another project", async () => {
      model.answerAtOnce();
      const { id } = await asMachine<{ id: string }>("POST", "/api/v2/issues/ANSWERS-1/asks", {
        question: SAME_AS_A_QUESTION,
        actor: { kind: "session", id: SESSION },
      });
      await asPerson("PUT", `/api/v2/asks/${id}/state`, {
        state: "answered",
        text: "Only after the bank says no.",
        expected_edited_at: null,
      });

      const lines = await until("dispatch related lists the answered question", async () => {
        const { code, stdout, stderr } = await runAs(SESSION, "related", [
          "--project",
          "DRAFTS",
          "--title",
          SAME_IN_OTHER_WORDS,
        ]);
        expect({ code, stderr }, stdout).toEqual({ code: 0, stderr: "" });
        const printed = stdout.trimEnd().split("\n");
        return printed.includes("Answered questions in other projects:") && printed;
      });

      expect(lines.map((line) => line.replace(/ → .*/, ""))).toEqual([
        MEANING_HEADER,
        `- DRAFTS-1 [in_progress] ${EARLIER}`,
        "Answered questions in other projects:",
        `- ANSWERS: ANSWERS-1 [in_progress] ${EARLIER}`,
        "  Answered. Open the link to read the answer.",
      ]);
    });

    test("dispatch related says why Dispatch refuses a project that does not exist", async () => {
      expect(
        await runAs(SESSION, "related", ["--project", "ABSENT", "--title", SAME_IN_OTHER_WORDS])
      ).toEqual({ code: 1, stdout: "PROJECT_NOT_FOUND: project not found\n", stderr: "" });
    });
  }
);
