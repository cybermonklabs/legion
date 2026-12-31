
def escape_for_a_person(tree, D8):
    """An agent's card is in the model's request before the save that this row lets fail."""
    p=LB+"host-records-claude-early-end.ts"; x=tree[p]
    x=one(x,""" * A person presses Esc during a turn, and then resumes another conversation in the same terminal. The first message that comes
 * there cannot be saved once,""",""" * A person presses Esc during a turn, and then resumes another conversation in the same terminal. The first message of a person
 * that comes there cannot be saved once,""")
    x=one(x,""" * Esc was for the conversation before. The build tells when the host hands the message over, and refuses the save after that.
 */""",""" * Esc was for the conversation before. The build tells when the host hands the message over, and refuses the save after that.
 * An agent's card cannot be shown here: Claude Code asks the model with it before that save.
 */""")
    x=one(x,"""    SENDERS.map((from) => () => escapedBeforeASwitch(scenarios, dir, from)),
""","""    [() => escapedBeforeASwitch(scenarios, dir, "person")],
""")
    x=one(x,"""async function escapedBeforeASwitch(
""","""async function escapedBeforeASwitch(
""")
    a=x.index("async function escapedBeforeASwitch("); b=x.index("/** Another plugin refuses the line of a message in an idle session",a)
    r=x[a:b]
    r=one(r,"""    await Bun.sleep(SETTLE_MS);
    if (isRead()) throw new Refusal("A request held the message although its save had failed");
""","""    await Bun.sleep(STORE_IS_AWAY_MS);
    if (isRead()) throw new Refusal("A request held the message although its save had failed");
""")
    r=one(r,"""    record(join(dir, "escaped-before-a-switch.jsonl"), { at: Date.now(), words, ...seen });
""","""    record(join(dir, "escaped-before-a-switch.jsonl"), { at: Date.now(), words, ...seen });
    if (seen.copies < 2)
      throw new Refusal(`The first copy went on, and Envoy sent no second one: ${JSON.stringify(seen)}`);
""")
    x=x[:a]+r+x[b:]
    d=x.index("/**\n * A person presses Esc during a turn, and then resumes")
    x=x[:d]+"""/** The plugin gives a message back once the store has kept it for a minute. */
const STORE_IS_AWAY_MS = 70_000;

"""+x[d:]
    tree[p]=x
