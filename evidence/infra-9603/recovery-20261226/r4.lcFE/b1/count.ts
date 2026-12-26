// bun count.ts < visible.md
const text = await Bun.stdin.text();
const shown = text
  .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1") // a Markdown link shows its label, not its address
  .replace(/^:::.*$/gm, ""); // an ask block's fence lines show nothing
console.log(shown.split(/\s+/).filter((word) => /[\p{L}\p{N}]/u.test(word)).length);
