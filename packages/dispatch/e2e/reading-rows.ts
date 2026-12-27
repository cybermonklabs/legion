import {
  DISPATCH_READING_FORMS,
  DISPATCH_READING_SURFACES,
  type DispatchReadingForm,
} from "@legion/contracts";
import { expect, type Locator, test } from "@playwright/test";

import type { Issue } from "../web/src/api/types";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  dashboardOrigin,
  getDocumentQuestions,
} from "./api";
import { expectStatusMark, issueReferenceName } from "./reference-surfaces";
import { sessionIds } from "./session-ids";

export const READING_SESSION_ID = sessionIds.tester;
export const READING_SESSION_TITLE = "Reading tester";
export const READING_SESSION_REFERENCE = `dispatch://agent/${READING_SESSION_ID}`;

const READING_SESSION_PICKED_NAME = "Old reading name";

export const READING_LEAD = "Compare";

const WORDED_LINK_WORDS = "kept words";

const READING_QUESTION_ID = "q1";
const READING_QUESTION = "Which reading goes first?";

const READING_COMMENT = "The cache warms at start-up.";

const SHORT_ID = 8;

const readingSession: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/reading",
  machine_id: "box-reading",
  roles: ["reading-reviewer"],
  session_id: READING_SESSION_ID,
  title: READING_SESSION_TITLE,
};

export interface ReadingWorld {
  readonly host: Issue;
  readonly keyed: Issue;
  readonly addressed: Issue;
  readonly linked: Issue;
  readonly question: string;
  readonly shortened: string;
  readonly forms: readonly DispatchReadingForm[];
}

const KEYS = ["CORE-1", "CORE-2", "CORE-3", "CORE-4"] as const;

export function readingQuestionBlock(): string {
  return `:::ask{#${READING_QUESTION_ID} urgency="med" multiple="false"}\n${READING_QUESTION}\n\n- Yes\n- No\n:::`;
}

async function settledQuestion(artifactId: string): Promise<string> {
  const read = async () =>
    ((await getDocumentQuestions(artifactId)).questions ?? []).find(
      (question) => question.block_id === READING_QUESTION_ID
    )?.reference ?? "";
  await expect
    .poll(read, { message: `the question block of ${artifactId} settles`, timeout: 60_000 })
    .not.toBe("");
  return read();
}

function carriedForms(): DispatchReadingForm[] {
  const { title } = test.info();
  const [, surface, armId] = /^([a-z0-9-]+)(?:\/([a-z0-9-]+))?:/u.exec(title) ?? [];
  const row = DISPATCH_READING_SURFACES.find((one) => one.surface === surface);
  const arm = armId === undefined ? undefined : row?.arms?.find((one) => one.arm === armId);
  if (row === undefined || (armId !== undefined && arm === undefined)) {
    throw new Error(
      `setup: "${title}" names no row of DISPATCH_READING_SURFACES, or no arm of one, before its colon`
    );
  }
  const uncarried = (arm ?? row).cannotCarry?.forms ?? [];
  return DISPATCH_READING_FORMS.filter((form) => !uncarried.includes(form));
}

export async function seedReadingWorld(): Promise<ReadingWorld> {
  const forms = carriedForms();
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([readingSession]);
  const host = await createIssue({
    project: "CORE",
    spec: `The reading host's spec.\n\n${readingQuestionBlock()}\n`,
    title: "Reading host",
  });
  const keyed = await createIssue({ project: "CORE", title: "Warm the cache" });
  const addressed = await createIssue({ project: "CORE", title: "Drain the queue" });
  const linked = await createIssue({ project: "CORE", title: "Ship the index" });
  const made = [host.key, keyed.key, addressed.key, linked.key];
  if (made.join() !== KEYS.join()) {
    throw new Error(`setup: the reading world made ${made.join(", ")}, not ${KEYS.join(", ")}`);
  }
  const comment = await createComment(keyed.key, { body: READING_COMMENT });
  return {
    addressed,
    forms,
    host,
    keyed,
    linked,
    question: await settledQuestion(host.primary_artifact_id),
    shortened: `dispatch://${keyed.key}/comment/${comment.id}`,
  };
}

export async function scopedTo(world: ReadingWorld, artifactId: string): Promise<ReadingWorld> {
  return { ...world, question: await settledQuestion(artifactId) };
}

export interface FormReading {
  readonly form: DispatchReadingForm;
  readonly written: string;
  readonly reference: string;
  readonly name: string;
  readonly reads: string;
  readonly status: string | undefined;
  readonly label: string | undefined;
  readonly opens: string | RegExp;
  readonly unread: string | undefined;
}

function formReading(world: ReadingWorld, form: DispatchReadingForm): FormReading {
  const issue = (named: Issue) => ({
    form,
    label: issueReferenceName(named),
    name: named.title,
    opens: `/issues/${named.key}`,
    reads: named.key,
    reference: `dispatch://${named.key}`,
    status: named.status,
  });
  const other = { label: undefined, status: undefined };
  switch (form) {
    case "bare-key":
      return { ...issue(world.keyed), unread: undefined, written: world.keyed.key };
    case "address": {
      const written = `dispatch://${world.addressed.key}`;
      return { ...issue(world.addressed), unread: written, written };
    }
    case "dashboard-url":
      return {
        ...issue(world.linked),
        unread: dashboardOrigin,
        written: `${dashboardOrigin}/issues/${world.linked.key}`,
      };
    case "question-id": {
      const written = `#${READING_QUESTION_ID}`;
      const ask = world.question.slice(world.question.lastIndexOf("/") + 1);
      return {
        ...other,
        form,
        name: READING_QUESTION,
        opens: new RegExp(`[/=]${ask}$`, "u"),
        reads: READING_QUESTION,
        reference: world.question,
        unread: written,
        written,
      };
    }
    case "short-id": {
      const id = world.shortened.slice(world.shortened.lastIndexOf("/") + 1);
      const prefix = id.slice(0, SHORT_ID);
      return {
        ...other,
        form,
        name: READING_COMMENT,
        opens: `/issues/${world.keyed.key}/comments/${id}`,
        reads: `${world.keyed.key} · comment by alice`,
        reference: world.shortened,
        unread: prefix,
        written: `dispatch://${world.keyed.key}/comment/${prefix}`,
      };
    }
    case "party":
      return {
        ...other,
        form,
        name: READING_SESSION_TITLE,
        opens: `/agents/${READING_SESSION_ID}/live`,
        reads: `@${READING_SESSION_TITLE}`,
        reference: READING_SESSION_REFERENCE,
        unread: READING_SESSION_PICKED_NAME,
        written: `[@${READING_SESSION_PICKED_NAME}](${READING_SESSION_REFERENCE})`,
      };
    case "worded-link":
      return {
        ...issue(world.host),
        label: undefined,
        reads: WORDED_LINK_WORDS,
        unread: undefined,
        written: `[${WORDED_LINK_WORDS}](dispatch://${world.host.key})`,
      };
  }
}

export function formReadings(
  world: ReadingWorld,
  forms: readonly DispatchReadingForm[] = world.forms
): FormReading[] {
  return forms.map((form) => formReading(world, form));
}

export function readingText(
  world: ReadingWorld,
  forms: readonly DispatchReadingForm[] = world.forms
): string {
  return `${READING_LEAD} ${formReadings(world, forms)
    .map((reading) => reading.written)
    .join(", ")}.`;
}

const FIRST_LINE_CHARACTERS = 160;

export function firstLineForms(world: ReadingWorld): DispatchReadingForm[][] {
  const groups: DispatchReadingForm[][] = [];
  for (const form of world.forms) {
    const last = groups.at(-1);
    const fits = (forms: readonly DispatchReadingForm[]) =>
      [...readingText(world, forms)].length <= FIRST_LINE_CHARACTERS;
    if (last !== undefined && fits([...last, form])) {
      last.push(form);
      continue;
    }
    if (!fits([form])) {
      throw new Error(`setup: the ${form} form alone is longer than a first line`);
    }
    groups.push([form]);
  }
  return groups;
}

export type ReadingShape = "link" | "inert" | "written";

export async function expectReadsReferences(
  scope: Locator,
  world: ReadingWorld,
  shape: ReadingShape,
  forms: readonly DispatchReadingForm[] = world.forms
): Promise<void> {
  if (shape === "written") {
    await expect(scope).toContainText(readingText(world, forms));
    return;
  }
  await expectReadsForms(scope, formReadings(world, forms), shape);
}

export async function expectReadsForms(
  scope: Locator,
  readings: readonly FormReading[],
  shape: "link" | "inert"
): Promise<void> {
  for (const { form, label, opens, reads, reference, status, unread } of readings) {
    const drawn = scope.locator(`[data-dispatch-ref="${reference}"]`).first();
    await expect(drawn, `the ${form} reads as its node's name`).toHaveText(reads);
    const mark = drawn.locator("svg[data-status-glyph]");
    if (status === undefined) {
      await expect(mark, `the ${form} draws no status mark`).toHaveCount(0);
    } else {
      await expectStatusMark(mark, status, `the ${form}`);
    }
    if (label === undefined) {
      await expect(drawn, `the ${form} is named by what it draws`).not.toHaveAttribute(
        "aria-label"
      );
    } else {
      await expect(drawn, `the ${form} is named by its key, status and title`).toHaveAttribute(
        "aria-label",
        label
      );
    }
    if (shape === "link") {
      await expect(drawn, `the ${form} opens its node`).toHaveAttribute("href", opens);
    }
    if (unread !== undefined) {
      await expect(scope, `the ${form} is not left as written`).not.toContainText(unread);
    }
  }
  await expect(scope).not.toContainText("dispatch://");
  if (shape === "inert") {
    await expect(scope.locator("a[href][data-dispatch-ref]")).toHaveCount(0);
  }
}
