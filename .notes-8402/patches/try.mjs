const load = async (w) => (await import(`./core/${w}/lib/attention.js`)).attention;
const run = (attention, text) => {
  const events = [], point = (o) => ({ line: 1, column: o + 1, offset: o, _index: 0, _bufferIndex: o });
  const context = { parser: { constructs: { insideSpan: { null: [attention] } } }, sliceSerialize: (t) => text.slice(t.start.offset, t.end.offset) };
  for (const m of text.matchAll(/\*+|_+|[^*_]+/g)) {
    const [a, b] = [m.index, m.index + m[0].length], sign = /[*_]/.test(m[0]);
    const token = { type: sign ? "attentionSequence" : "data", start: point(a), end: point(b) };
    if (sign) { const before = text[a - 1] ?? " ", after = text[b] ?? " "; token._open = after !== " "; token._close = before !== " "; }
    events.push(["enter", token, context], ["exit", token, context]);
  }
  const result = attention.resolveAll(events, context); if (result !== events) throw new Error("another array"); return result.map(([k, t]) => `${k[1]}${t.type}:${t.start.offset}-${t.end.offset}`).join(" ");
};
const [old, now] = [await load("package"), await load("w")];
for (const text of ["a **b** c", "*a* *b*", "**a *b* c**"]) console.log(text, run(old, text) === run(now, text), "\n ", run(old, text), "\n ", run(now, text));
let differ = 0, n = 0, s = 5; const rnd = (k) => { s = (s * 48271) % 2147483647; return s % k; };
for (let i = 0; i < 60000; i++) { let t = ""; for (let k = 2 + rnd(24); k > 0; k--) t += ["*", "*", "**", "***", "_", "__", "a", "b", " ", " "][rnd(10)]; n++; if (run(old, t) !== run(now, t) && differ++ < 4) console.log("DIFFER", JSON.stringify(t), "\n ", run(old, t), "\n ", run(now, t)); }
console.log(`${n} texts, ${differ} differ`);
