export function texts(seed, n, each) {
  let s = seed; const rnd = () => { s = (s * 1103515245 + 12345) & 0x7fffffff; return s / 0x7fffffff; };
  const pick = (x) => x[Math.floor(rnd() * x.length)];
  const bits = ["some", "words", "of", "a", "www.e.org/a", "https://e.org/p?q=1", "me@e.org", "INFRA-8402", "INFRA-8402/spec", "(INFRA-12)", "xINFRA-12", "dispatch://INFRA-8402/spec#b-r1", "dispatch://INFRA-8402/comment/0a1b", "@someone", "@some-one.x", "a@b", "@team/x", "#123", "owner/repo#12", "ftp://e.org/a", "mailto:me@e.org", "xmpp:me@e.org/a", "www.e.org.", "https://e.org/a_b_(c),", "http://", "www.", "http", "w", "**b**", "*i*", "_u_", "~~s~~", "`c`", "``c ` d``", "[l](/u)", "[l][r]", "[^1]", "![i](/a.png)", "<br>", "<b>x</b>", "\\*", "\\", "\\\\", "&amp;", "&#35;", "&", "é", "😀", "$x$", ":name[t]{a=b}", "*", "**", "_", "~", "`", "[", "]", "(", ")", "!", "<", ">", "|", ":", "1.", "-", "#", "\u0000", "\ufeff", "\u00a0"];
  const gap = [" ", " ", " ", " ", "  ", "", "\t"], end = ["\n", "\n", "\n", " \n", "  \n", "   \n", "\\\n", "\t\n", " \t \n", "\r\n", "\r"];
  const lead = ["", "", "", "", "> ", "- ", "  ", "1. ", "## ", "    ", "| a | b |\n| - | - |\n| "];
  const some = (k) => { let t = ""; for (let w = 1 + Math.floor(rnd() * k); w > 0; w--) t += pick(bits) + pick(gap); return t.trimEnd(); };
  const row = (c) => `| ${Array.from({ length: c }, () => some(5).replaceAll("|", "\\|")).join(" | ")} |`;
  const whole = [
    () => { const c = 1 + Math.floor(rnd() * 4); return [row(c), `|${" - |".repeat(c)}`, ...Array.from({ length: Math.floor(rnd() * 20) }, () => row(c))].join("\n"); },
    () => Array.from({ length: 1 + Math.floor(rnd() * 20) }, () => `${"  ".repeat(Math.floor(rnd() * 3))}${pick(["- ", "1. ", "- [ ] ", "- [x] "])}${some(8)}`).join("\n"),
    () => Array.from({ length: 1 + Math.floor(rnd() * 12) }, () => `> ${some(8)}`).join("\n"),
  ];
  for (let i = 0; i < n; i++) {
    if (i % 3 === 0) { let t = ""; for (let k = 1 + Math.floor(rnd() * 5); k > 0; k--) t += `${pick(whole)()}\n\n`; each(t); continue; }
    let t = pick(lead); const lines = 1 + Math.floor(rnd() * (rnd() < 0.03 ? 300 : 14));
    for (let l = 0; l < lines; l++) { const w = Math.floor(rnd() * 12); for (let k = 0; k < w; k++) t += pick(bits) + pick(gap); t += pick(end); if (rnd() < 0.12) t += pick(["\n", "\n", "\n> ", "\n- ", "\n```\n", "\n[r]: /r\n\n", "\n[^1]: n\n\n"]) + pick(lead); }
    each(t);
  }
}
export function signs(seed, n, each) {
  let s = seed; const rnd = () => { s = (s * 48271) % 2147483647; return s / 2147483647; };
  const pick = (x) => x[Math.floor(rnd() * x.length)];
  const bits = ["*", "*", "**", "**", "***", "****", "*****", "_", "_", "__", "___", "~", "~~", "~~", "~~~", "a", "b", "a", "b", " ", " ", " ", ".", "(", ")", "\u00e9", "[a", "](/u)", "`", "![", "\\", "\n", "]", "www.a.b", "INFRA-1"];
  for (let i = 0; i < n; i++) { let t = pick(["", "", "", "> ", "- ", "# ", "| a |\n| - |\n| "]); for (let k = 2 + Math.floor(rnd() * (rnd() < 0.1 ? 200 : 30)); k > 0; k--) t += pick(bits); each(`${t}\n`); }
}
