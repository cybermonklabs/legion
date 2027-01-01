import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { decode } from "@toon-format/toon";
import { renderInbound } from "../delivery";
import { sessionAnswerRelationPhrase } from "../session-answer-relations";

interface AskReplyFixture {
  readonly issue_key: string;
  readonly ask_id: string;
  readonly sessions: Readonly<Record<"A" | "B" | "C" | "D", string>>;
  readonly copies: readonly AskReplyCopy[];
  readonly stand_in: StandInCase;
}

interface AskReplyCopy {
  readonly reply: "first" | "third";
  readonly reader: "A" | "B" | "C" | null;
  readonly topic: string;
  readonly relation: string | null;
  readonly envelope: unknown;
}

interface StandInCase {
  readonly ask_id: string;
  readonly owners: readonly string[];
  readonly copies: readonly StandInCopy[];
}

interface StandInCopy {
  readonly reader: string;
  readonly topic: string;
  readonly relation: string;
  readonly envelope: { readonly payload: string };
}

type RecordedCopy = AskReplyCopy & {
  readonly reader: NonNullable<AskReplyCopy["reader"]>;
  readonly relation: string;
};

type Card = { envoy: Record<string, unknown> & { dispatch: Record<string, unknown> } };

const fixture = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/ask-reply-recipients.json", import.meta.url),
    "utf8"
  )
) as AskReplyFixture;

const { A, B, C } = fixture.sessions;
const E = "session-e";

function copyOf(reply: AskReplyCopy["reply"], reader: AskReplyCopy["reader"]): AskReplyCopy {
  const found = fixture.copies.find((copy) => copy.reply === reply && copy.reader === reader);
  if (found === undefined) throw new Error(`the fixture holds no ${reply} reply for ${reader}`);
  return found;
}

function cardOf(copy: AskReplyCopy, session: string): Card {
  return decode(renderInbound(JSON.stringify(copy.envelope), session, copy.topic).content) as Card;
}

function expectOwnersCard(card: Card, askID = fixture.ask_id): void {
  expect({
    relation: card.envoy.dispatch["relation"],
    reply_with: card.envoy["reply_with"],
    waiting_on: card.envoy.dispatch["waiting_on"],
  }).toEqual({
    relation: "replied on your ask",
    reply_with: {
      command: `dispatch comment --issue ${fixture.issue_key} --body ... --reply-to-ask ${askID}`,
    },
    waiting_on: "agent",
  });
}

function expectOthersCard(card: Card): void {
  expect({
    relation: card.envoy.dispatch["relation"],
    reply_with: card.envoy["reply_with"],
    waiting_on: card.envoy.dispatch["waiting_on"],
  }).toEqual({ relation: "commented on an issue", reply_with: undefined, waiting_on: undefined });
}

describe("a person's reply on A's ask, as each session's card reads the copy it was handed", () => {
  // If this test fails because it is brittle, delete it.
  test("A, which asked, and C, which follows, read a reply on their own ask on their own topics", () => {
    expectOwnersCard(cardOf(copyOf("first", "A"), A));
    expectOwnersCard(cardOf(copyOf("first", "C"), C));
  });

  test("A reads the reply that reached it after it left its ask as a reply on its own ask", () => {
    expectOwnersCard(cardOf(copyOf("third", "A"), A));
  });

  test("B, credited on the issue's spec, reads a comment on an issue, as its answers read does", () => {
    const copy = copyOf("first", "B");
    const card = cardOf(copy, B);

    expectOthersCard(card);
    expect(card.envoy["re"]).toBe(`dispatch://${fixture.issue_key}/ask/${fixture.ask_id}`);
    expect(card.envoy.dispatch["question"]).toBe("Which database backs the queue?");
    expect(card.envoy.dispatch["reply"]).toBe("Which pool size do you need?");
    expect(card.envoy.dispatch["state"]).toBe("open");
  });

  test("a subscriber of the issue reads a comment on an issue, and A, which also subscribes to the issue, its own ask", () => {
    const copy = copyOf("first", null);

    expectOthersCard(cardOf(copy, E));
    expectOwnersCard(cardOf(copy, A));
  });

  // If this test fails because it is brittle, delete it.
  test("every copy's card names the relation the reader's answers read gives the same reply", () => {
    const recorded = fixture.copies.filter(
      (copy): copy is RecordedCopy => copy.reader !== null && copy.relation !== null
    );
    expect(recorded.map((copy) => `${copy.reply} ${copy.reader}`)).toEqual([
      "first A",
      "first B",
      "first C",
      "third A",
    ]);
    for (const copy of recorded) {
      expect(cardOf(copy, fixture.sessions[copy.reader]).envoy.dispatch["relation"]).toBe(
        sessionAnswerRelationPhrase(copy.relation)
      );
    }
  });
});

describe("a reply too large for the bus, on an ask seven sessions own, as each session's card reads the stand-in it was handed", () => {
  const standIn = fixture.stand_in;
  const wholeBody = "Ship to the region whose queue is nearest. ".repeat(150);

  function standInOf(reader: string): StandInCopy {
    const found = standIn.copies.find((copy) => copy.reader === reader);
    if (found === undefined) throw new Error(`the fixture holds no stand-in for ${reader}`);
    return found;
  }

  function standInCards(copy: StandInCopy): [Card, Card] {
    const raw = JSON.stringify(copy.envelope);
    return [
      decode(renderInbound(raw, copy.reader, copy.topic).content) as Card,
      decode(renderInbound(raw, copy.reader, copy.topic, { body: wholeBody }).content) as Card,
    ];
  }

  test("each owner reads a reply on its own ask on its own topic, before and after its body is read whole", () => {
    for (const owner of standIn.owners) {
      const [arrived, whole] = standInCards(standInOf(owner));

      expectOwnersCard(arrived, standIn.ask_id);
      expectOwnersCard(whole, standIn.ask_id);
      expect(whole.envoy.dispatch["reply"]).toBe(wholeBody);
    }
  });

  test("B, credited on the issue's spec, reads a comment on an issue, before and after its body is read whole", () => {
    for (const card of standInCards(standInOf(B))) expectOthersCard(card);
  });

  // If this test fails because it is brittle, delete it.
  test("every stand-in's card names the relation the reader's answers read gives the reply", () => {
    for (const copy of standIn.copies) {
      for (const card of standInCards(copy)) {
        expect(card.envoy.dispatch["relation"]).toBe(sessionAnswerRelationPhrase(copy.relation));
      }
    }
  });
});
