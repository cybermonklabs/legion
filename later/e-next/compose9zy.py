
def refusals_are_recorded(tree, D8):
    """Dispatch may refuse a person's message at moments while two terminals are open: the spec names that limit."""
    p=LB+"host-records-claude-two-terminals.ts"; t=tree[p]
    t=one(t,"""  assert(
    all.every(({ refusals }) => refusals.length === 0),
    `Dispatch refused a person's message while two terminals were open: ${JSON.stringify(all.map(({ refusals }) => refusals))}`
  );
""","")
    t=one(t,""" * It runs once, and the person reads one result, which says what it printed.
 */""",""" * It runs once, and the person reads one result, which says what it printed. The second terminal registers no delivery modes,
 * so Dispatch refuses a message at some moments: the row sends it again and records that.
 */""")
    t=one(t,"""  const letGoAfterMs = Date.now() - sentAt;
""","""  const letGoAt = Date.now();
  const letGoAfterMs = letGoAt - sentAt;
""")
    t=one(t,"""  const seen = {
    pidsAtItsStart: terminals(),
""","""  const copies = new Set(
    relay.deliveries.slice(floor).filter(({ data }) => data.includes(name)).map(({ reply }) => reply)
  );
  const givenBack = relay.replies.filter(
    ({ at, subject, data }) => at >= letGoAt && copies.has(subject) && /^refused:/.test(data)
  ).length;
  const seen = {
    pidsAtItsStart: terminals(),
    givenBack,
""")
    t=one(t,"""  if (seen.pidsAtItsStart.length < 2)
    throw new Refusal(
      `Only one terminal came to start the command, which ran once and had one result: ${JSON.stringify(seen)}`
""","""  if (seen.pidsAtItsStart.length < 2 && givenBack === 0)
    throw new Refusal(
      `Only one terminal had to do with the command, which ran once and had one result: ${JSON.stringify(seen)}`
""")
    tree[p]=t
