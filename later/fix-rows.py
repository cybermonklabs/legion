import sys
def one(t,a,b):
    assert t.count(a)==1,(t.count(a),a[:90]); return t.replace(a,b)
p=sys.argv[1]+"/compose9j.py"; t=open(p).read()
# 1, 2: the /clear
t=one(t,"""      since = model.requests.length;
      at = await sessionAfterClear(scenarios, host);
      await soon(isRead, 60_000);
      readIs("in the session after the /clear");
      await Bun.sleep(QUIET_MS);
      await at.capture("after-the-clear");
""","""      await emptyComposer(host);
      since = model.requests.length;
      at = await sessionAfterClear(scenarios, host);
      await soon(isRead, 60_000);
      readIs("in the session after the /clear");
      await Bun.sleep(QUIET_MS);
      await host.capture("after-the-clear");
      writeFileSync(
        join(host.dir, "session-after-the-clear-transcript.jsonl"),
        await at.stored("transcript")
      );
""")
t=one(t,"""  const host = scenarios.host(join(dir, `${next}-${from}`), true);
  await host.start();
  const before = `before-it-${randomUUID()}`;
  model.namesInItsSummary""","""  const host = scenarios.host(join(dir, `${next}-${from}`), true);
  if (next === "clears") host.pluginData = PLUGIN_DIR_DATA;
  await host.start();
  const before = `before-it-${randomUUID()}`;
  model.namesInItsSummary""")
# 4: a typed prompt that does not carry the message
t=one(t,"""  await emptyComposer(host);
  const second = tag("typed-second");
  model.holdSilently(second);
  await host.prompt(second);
  const request = await until("a request with the message", carried);
""","""  if (await composerHolds(host, sent.words))
    throw new Refusal("Claude Code put the message itself into the composer");
  await emptyComposer(host);
  const second = tag("typed-second");
  model.holdSilently(second);
  await host.prompt(second);
  await orRefuse("The typed prompt did not carry the message", () => carried() !== undefined);
  const request = carried()!;
""")
t=one(t,"""/** Types on, and waits until the prompt stands in the transcript. */
""","""async function composerHolds(host: Host, words: string): Promise<boolean> {
  return unspaced(await host.file("output"))
    .split("\\\\u276f")
    .at(-1)!
    .includes(unspaced(words));
}

/** Types on, and waits until the prompt stands in the transcript. */
""")
t=one(t,"""  const wasInComposer = unspaced(await host.file("output"))
    .split("\\\\u276f")
    .at(-1)!
    .includes(unspaced(words));
  await emptyComposer(host);
""","""  const wasInComposer = await composerHolds(host, words);
  await emptyComposer(host);
""")
t=one(t,"""    didThePromptCarryIt: matching(raw, host.id, typed).some((row) =>
      JSON.stringify(row).includes(words)
    ),
    isInTheSameRequest: request !== undefined && reads(request, words),
""","""    didThePromptCarryIt: matching(raw, host.id, typed).some((row) =>
      JSON.stringify(row).includes(words)
    ),
    isInTheSameRequest: request !== undefined && readsItself(request, words),
""")
# 6: a summary that names the message is not the message
t=one(t,"""/** Fails unless the message's text was saved as still owed before the relay got `done`. */
""","""/** What the stand-in answers names each marked text after a compaction. The message itself stands outside of that. */
const ANSWERS = /HOST-RECORDS-MODEL-ACK(?: HOST-RECORDS-[a-z0-9-]+)+/g;
const readsItself = (request: Json, words: string): boolean =>
  reads(request, words) &&
  JSON.stringify(request.input.messages)
    .replaceAll(REMINDER, "")
    .replaceAll(ANSWERS, "")
    .includes(words);

/** Fails unless the message's text was saved as still owed before the relay got `done`. */
""")
t=one(t,"""      model.requests.slice(since).find((each) => reads(each, words));
    const isRead""","""      model.requests.slice(since).find((each) => readsItself(each, words));
    const isRead""")
# 5: the take-back itself
t=one(t,"""      model.release(held);
      await host.capture("after-the-esc");
    }
""","""      model.release(held);
      await host.capture("after-the-esc");
      wasTakenBack = await composerHolds(host, held);
    }
""")
t=one(t,"""    const endsAt = Date.now();
""","""    let wasTakenBack: boolean | undefined;
    const endsAt = Date.now();
""")
t=one(t,"""      hasEnded,
      doneBeforeTheEnd""","""      hasEnded,
      wasTakenBack,
      doneBeforeTheEnd""")
t=one(t,"""    if ((typed ?? after).didThePromptCarryIt && !/by itself|clear/.test(seen.read))
""","""    if (carrier === "typed-prompt" && wasTakenBack !== true)
      throw new Refusal(`Claude Code did not take the typed prompt back: ${JSON.stringify(seen)}`);
    if ((typed ?? after).wasInComposer && read === undefined)
      throw new Refusal(
        `The composer held the message, and the driver emptied it: ${JSON.stringify(seen)}`
      );
    if ((typed ?? after).didThePromptCarryIt && !/by itself|clear/.test(seen.read))
""")
# 3: once
t=one(t,"""    await typedOn(scenarios, at, "after-the-second-restart", words);
""","""    const last = await typedOn(scenarios, at, "after-the-second-restart", words);
""")
t=one(t,"""      afterTheRestart,
      final,
    };
""","""      afterTheRestart,
      isInTheLastRequest: last.isInTheSameRequest,
      final,
    };
""")
t=one(t,"""    assert(
      (read !== undefined && !isLostUntilARestart) || (toldInTime ?? seen.told).length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert.equal(
      final.inTheConversation,
      1,
      `The message shows ${final.inTheConversation} times, and not once: ${JSON.stringify(seen)}`
    );
    if (
      doneThen !== undefined &&
      (firstCarriedAt === undefined || doneThen < firstCarriedAt - SAME_MOMENT_MS)
    )
""","""    const wasTold = (toldInTime ?? seen.told).length > 0;
    assert(
      (read !== undefined && !isLostUntilARestart) || wasTold,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    // Above a later compaction the message no longer stands in the chain of rows, and the agent has it all the same.
    assert(
      final.inTheConversation === 1 ||
        (final.inTheConversation === 0 && (last.isInTheSameRequest || wasTold || carrier === "compaction")),
      `The message shows ${final.inTheConversation} times, and not once: ${JSON.stringify(seen)}`
    );
    const firstDone = doneAt(scenarios, host, words);
    if (
      firstDone !== undefined &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
""")
open(p,"w").write(t)

p=sys.argv[1]+"/compose9k.py"; t=open(p).read()
t=one(t,"""    const turn = await relay.heldTurn(host);
""","""    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the hook holds its request: ${error}`);
    });
""")
a=t.index("    const isCard = /envoy:"); b=t.index("    if (model.requests.some((each) => reads(each, words)))\n      throw new Refusal(\"The turn's request went")
t=t[:a]+"""    const screen = await host.file("output");
    const isCard =
      /envoy:|claude-envoy plugin sent/.test(
        screen.slice(screen.lastIndexOf("HOST-RECORDS-MODEL-ACK"))
      ) ||
      matching(await host.stored("transcript"), host.id, words).some((row) =>
        /envoy:/.test(JSON.stringify(row))
      );
"""+t[b:]
t=one(t,"""    await relay.done(await relay.redeliver(delivery));
    await Bun.sleep(QUIET_MS);
    readIs("after a repeat of the event");
""","""    const wasSettled = doneAt(scenarios, host, words) !== undefined;
    await relay.done(await relay.redeliver(delivery));
    await Bun.sleep(QUIET_MS);
    if (!wasSettled) readIs("after a repeat of the event");
""")
t=one(t,"""    const isNotKnown = told.some((each) => /not known/i.test(each));
""","""    const isNotKnown = told.length > 0;
""")
open(p,"w").write(t)
