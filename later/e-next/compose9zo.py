
def side_questions(tree, D8):
    """The relay change shows a side question that no process will answer as one card, and says so where the agent may have had it."""
    h=LB+"host-records-claude-handled.ts"
    t=tree.get(h) or G("show",f"{D8}:{h}")
    t=one(t,"""      const content = (input.messages as Json[]).findLast(
        (message) => message.role === "user"
      )?.content;
      return text(Array.isArray(content) ? content.slice(-1) : content).includes(words);
    }).length;
""","""      const content = (input.messages as Json[]).findLast(
        (message) => message.role === "user"
      )?.content;
      const last = text(Array.isArray(content) ? content.slice(-1) : content);
      return last.includes(words) && !CARD.test(last);
    }).length;
  const cards = async (words: string): Promise<string[]> =>
    matching(await host.stored("transcript"), host.id, words).map(rowText);
  const wasHandedOver = async (id: string): Promise<boolean> =>
    jsonl(await host.stored("records")).some(
      (row) => row.kind === "hand-over" && row.payload.identity.person?.id === id
    );
""")
    for name,shown in (("before-question",1),("before-answer",1)):
        a=t.index(f'      name: "{name}",'); b=t.index('end: "passed-over",',a)
        t=t[:b]+'end: "conversation",'+t[b+len('end: "passed-over",'):]
    a=t.index('      name: "answered-unrecorded",'); b=t.index('end: "passed-over",',a)
    t=t[:b]+'end: "answered-side-question",'+t[b+len('end: "passed-over",'):]
    t=one(t,"""    relay.assertHeld(delivery);
    await host.capture(`${cut.name}-before-kill`);
""","""    relay.assertHeld(delivery);
    const handedOver = await wasHandedOver(id);
    await host.capture(`${cut.name}-before-kill`);
""")
    t=one(t,"""    assert.equal(end!.payload.outcome.kind, cut.end);
    await repeated(scenarios, host, { words, delivery }, 0);
    await handed(scenarios, host, delivery.data, words, 0);
""","""    const after = await cards(words);
    record(join(host.dir, "side-question-ends.jsonl"), {
      cut: cut.name,
      outcome: end!.payload.outcome,
      handedOver,
      cards: after,
    });
    assert.equal(end!.payload.outcome.kind, cut.end);
    const shown = cut.end === "conversation" ? 1 : 0;
    assert.equal(after.length, shown, `The question of ${cut.name} shows not ${shown} times`);
    for (const card of after) {
      assert(CARD.test(card), `The question of ${cut.name} does not show as a card: ${card}`);
      assert.equal(
        card.includes(MAY_BE_A_REPEAT),
        handedOver || cut.asked > 0,
        `The card of ${cut.name} says wrongly whether it may be a repeat: ${card}`
      );
    }
    await repeated(scenarios, host, { words, delivery }, shown);
    await handed(scenarios, host, delivery.data, words, shown);
""")
    t=one(t,"""  await handled(scenarios, host, "asked-twice-link");
  await offered();
""","""  await handled(scenarios, host, "while-away-link");
  await offered();
  const away = tag("side-while-away");
  await host.kill();
  const sent = await relay.person(host.id, away, "btw");
  await host.start(true);
  await until("the question that came while the session was away to show", async () =>
    (await cards(away)).length > 0 ? true : undefined
  );
  await relay.done(await relay.delivery(host.id, away));
  await Bun.sleep(AWAY_QUIET_MS);
  const awayCards = await cards(away);
  record(join(host.dir, "side-question-ends.jsonl"), {
    cut: "while-away",
    messageId: sent.id,
    cards: awayCards,
    asked: asked(away),
    answers: await answers(sent.id),
  });
  assert(
    awayCards.length === 1 && CARD.test(awayCards[0]!) && !awayCards[0]!.includes(MAY_BE_A_REPEAT),
    `A question that came while the session was away does not show once, as a plain card: ${JSON.stringify(awayCards)}`
  );
  assert.deepEqual([asked(away), await answers(sent.id)], [0, 0], "That question was asked");

  await handled(scenarios, host, "asked-twice-link");
  await offered();
""")
    t=one(t,"""const HOUR_MS = 3_600_000;
""","""const HOUR_MS = 3_600_000;
const AWAY_QUIET_MS = 10_000;
/** A message of a person or an agent shows as a card with this header, and a side question's request holds its words alone. */
const CARD = /^envoy:$/m;
/** The last line of a message that the agent may have had before a crash. */
const MAY_BE_A_REPEAT =
  "This may be a repeat: the session ended before it could tell whether you had this message.";
""")
    tree[h]=t
    c=LB+"host-records-codex-scenarios.ts"
    t=tree.get(c) or G("show",f"{D8}:{c}")
    t=one(t,"""      this.model.requests.filter(({ latest }) => latest.includes(`HOST-RECORDS-SIDE:${id}`)).length;
""","""      this.model.requests.filter(
        ({ latest }) => latest.includes(`HOST-RECORDS-SIDE:${id}`) && !latest.includes("envoy:")
      ).length;
""")
    t=one(t,"""    assert.equal(host.shown(late).length, 0, "A late side question showed in the conversation");
""","""    await until("the side question that the kill cut to show", () =>
      host.shown(late).length > 0 ? true : undefined
    );
    await host.idle();
    const cards = host.shown(late).map(({ text }) => text);
    record(join(host.dir, "side-question-ends.jsonl"), { cards });
    assert(
      cards.length === 1 &&
        cards[0]!
          .trimEnd()
          .endsWith(
            "This may be a repeat: the session ended before it could tell whether you had this message."
          ),
      `A side question that a kill cut does not show once, with the line that it may be a repeat: ${JSON.stringify(cards)}`
    );
""")
    t=one(t,"""      "A side question that the kill cut was answered"
    );
""","""      "A side question that the kill cut was answered"
    );

    const away = `HOST-RECORDS-SIDE:${randomUUID()}`;
    await host.kill();
    const awayMessage = await this.relay.person(host.id, away, "btw");
    const before = this.relay.deliveries.length;
    await host.resume();
    await this.relay.settled(host.id, away, before);
    await host.idle();
    const plain = host.shown(away).map(({ text }) => text);
    record(join(host.dir, "side-question-ends.jsonl"), { cards: plain });
    assert(
      plain.length === 1 && !plain[0]!.includes("This may be a repeat"),
      `A question that came while the session was away does not show once, as a plain card: ${JSON.stringify(plain)}`
    );
    const awayId = away.slice(away.indexOf(":") + 1);
    assert.deepEqual(
      [asked(awayId), await answers(awayMessage.id, awayId)],
      [0, 0],
      "A question that came while the session was away was asked"
    );
""")
    tree[c]=t
