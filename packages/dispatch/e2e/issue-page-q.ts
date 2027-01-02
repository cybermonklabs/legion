import { expect } from "@playwright/test";

import { answerAsk, createAsk, getArtifact, getAsk, seedAskWithQuestion } from "./api";
import { seedWholeIssue } from "./issue-layout-seed";
import { asPlanner } from "./issue-layout-seed-support";
import { longWords, READER } from "./issue-page-g";

interface DecisionsLayoutSeed {
  readonly answered: string;
  readonly key: string;
  readonly spec: string;
  readonly waiting: string;
}

export async function seedDecisionsLayout(): Promise<DecisionsLayoutSeed> {
  const seeded = await seedWholeIssue();
  const answered = await seedAskWithQuestion(
    seeded.key,
    { question: longWords("asked", 160), urgency: "high" },
    asPlanner
  );
  await answerAsk(answered.id, {
    expected_edited_at: answered.edited_at ?? null,
    selected: [],
    text: "The first of the two.",
  });
  const waiting = await seedAskWithQuestion(
    seeded.key,
    { question: longWords("waits", 160), urgency: "high" },
    asPlanner
  );
  expect(
    (await getAsk(waiting.id)).ask.waiting_on_person,
    "the seeded open question does not wait on the reader"
  ).toBe(READER);
  await createAsk(
    seeded.key,
    {
      question: "Read [the notes](https://example.com/notes) first. Do they hold?",
      urgency: "med",
    },
    asPlanner
  );
  return {
    answered: answered.id,
    key: seeded.key,
    spec: (await getArtifact(seeded.specArtifactId)).slug,
    waiting: waiting.id,
  };
}
