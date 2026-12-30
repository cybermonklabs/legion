import json,sys
out,src=sys.argv[1],open(sys.argv[2]).read()
plants=json.load(open('/legion/scratch/tmp/faults/mailbox-orders.json'))
new={
"takes a second page from the place":("  if (isDone || isOld ||","  if ((isDone && isOtherStore) || isOld ||"),
"takes the first page of another mailbox":(": isDone || after.isFirst)",": isDone)"),
"the answered place outlives an unread copy":("...(isReached(answered) && !isBack ? { answered } : {}),","...(answered === undefined ? {} : { answered }),"),
"trusts its confirmation though the page shows the message again":("isReached(answered) && !isBack","isReached(answered)"),
"its own place outlives an unread copy":("...(isReached(ownPlace) && isOwn\n","...(ownPlace !== undefined\n"),
}
for p in plants:
    if p["build"] in new: p["from"],p["to"]=new[p["build"]]
f="packages/envoy-client/src/native/mailbox.ts"
more=[
("new: a numbered page drops the answered place","...(isReached(answered) && !isBack ? { answered } : {}),","...(isReached(answered) && !isBack && isOwn && page.copies.every(({ seq, message_id }) => seq > answered.seq || isComplete(current, message_id)) ? { answered } : {}),"),
("new: the second page of another mailbox asks for nothing",": isDone || after.isFirst)",": after.isFirst)"),
("new: every owed place counts as new","return owed !== undefined && (state.sentPlace === undefined || owed.seq > state.sentPlace);","return owed !== undefined;"),
("new: no owed place counts as new","return owed !== undefined && (state.sentPlace === undefined || owed.seq > state.sentPlace);","return false;"),
("new: keeps no place that was sent","return spot === undefined ? state : { ...state, sentPlace: higher(spot.seq, state.sentPlace) };","return state;"),
("new: a break forgets the place that was sent","    reading: \"none\",\n    version: state.version + 1,\n    number: { seq: 0n, log_seq: 0n, log_id: \"\" },\n    reach: higher(","    reading: \"none\",\n    sentPlace: undefined,\n    version: state.version + 1,\n    number: { seq: 0n, log_seq: 0n, log_id: \"\" },\n    reach: higher("),
("new: a reset forgets the place that was sent","    reading: \"again\",\n","    reading: \"again\",\n    sentPlace: undefined,\n"),
("new: another mailbox keeps the place that was sent","    savedGaps: state.savedGaps,\n  };\n}\n\nexport function isNext","    savedGaps: state.savedGaps,\n    sentPlace: state.sentPlace,\n  };\n}\n\nexport function isNext"),
("new: a lost list owes no read","version: state.version + 1, isReadOwed: true };","version: state.version + 1 };"),
("new: a page from before the lost list counts","return { ...state, version: state.version + 1, isReadOwed: true };","return { ...state, isReadOwed: true };"),
("new: the read after a lost list stays owed","    ...reading,\n","    ...reading,\n    ...(isReadOwed ? { isReadOwed } : {}),\n"),
("new: a discarded page tells no number","state: heldBack(numbersOf(state, page), page, now, random),","state: heldBack(state, page, now, random),"),
("new: the own place keeps its old log at the page's number","{ ownPlace: ownPlace.seq === through.seq ? through : ownPlace }","{ ownPlace }"),
("new: another mailbox keeps the last handled one","    savedGaps: state.savedGaps,\n  };\n}\n\nexport function isNext","    savedGaps: state.savedGaps,\n    lastHandled: state.lastHandled,\n  };\n}\n\nexport function isNext"),
("new: an old read's page of a third mailbox asks for nothing","isOld ? !state.leftStores.has(page.mailbox_id) :","isOld ? false :"),
("new: an old read's page of a left mailbox asks once more","isOld ? !state.leftStores.has(page.mailbox_id) :","isOld ? true :"),
("new: a move forgets the other mailbox that was named","    ...(state.otherStore === undefined || state.otherStore === store\n      ? {}\n      : { otherStore: state.otherStore }),\n",""),
("new: a left mailbox keeps no unfinished number","    passed: state.leftStores.get(store) ?? [],\n",""),
("new: a named wait has no end of a day","const { until } = pause(retry_after_ms, now, random);","const until = now + retry_after_ms;"),
]
plants+=[{"build":b,"file":f,"from":a,"to":c} for b,a,c in more]
plants+=[
{"build":"session: the pause goes by the place of the answered request","at":"test/native/mailbox-order-calls.ts","from":"answer.seq >= sentPlace","to":"answer.seq >= (sent.spot?.seq ?? 0n)"},
{"build":"session: a put off copy of the left mailbox counts as known","at":"test/native/mailbox-order-host.ts","from":"    if (!isSameStore) return new Set(this.opens.map(({ key }) => key));\n","to":""},
{"build":"session: a refused message counts as known in another mailbox","at":"test/native/mailbox-order-host.ts","from":"return new Set(this.opens.map(({ key }) => key));","to":"return new Set([...this.opens.map(({ key }) => key), ...this.refused]);"},
]
for p in plants:
    n=(src if "at" not in p else open(sys.argv[2].replace("src/native/mailbox.ts",p["at"])).read()).count(p["from"])
    if n!=1: print("SITE",n,p["build"])
json.dump(plants,open(out,'w'),indent=1)
print(len(plants))
