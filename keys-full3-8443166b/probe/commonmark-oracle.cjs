const { readFileSync } = require("node:fs");
const { createRequire } = require("node:module");
const { resolve } = require("node:path");

const root = process.env.L3830_COMMONMARK_ROOT;
if (!root) throw new Error("L3830_COMMONMARK_ROOT must name the independently installed commonmark package");
const load = createRequire(resolve(root, "package.json"));
const metadata = load("./package.json");
if (metadata.name !== "commonmark" || metadata.version !== "0.31.2") {
  throw new Error("The oracle must be commonmark 0.31.2, not the candidate's Markdown parser");
}
const { Parser } = load(root);
const parser = new Parser();
const words = (value) => value.replace(/\s+/g, " ").trim();
function children(node) {
  const result = [];
  for (let at = node.firstChild; at; at = at.next) result.push(at);
  return result;
}
function text(node) {
  if (node.type === "softbreak" || node.type === "linebreak") return " ";
  if (node.literal !== null && node.literal !== undefined) return node.literal;
  return children(node).map(text).join("");
}
function block(node) {
  const content = ["document", "block_quote", "list", "item"].includes(node.type)
    ? children(node).map(block) : [];
  switch (node.type) {
    case "document": return ["doc", content];
    case "block_quote": return ["quote", content];
    case "list": return node.listType === "ordered"
      ? ["ordered", node.listStart, content] : ["bullet", content];
    case "item": {
      if (content[0]?.[0] !== "p") content.unshift(["p", ""]);
      let checked = null;
      // CommonMark has no tasks: GFM's box, alone or before words, makes the item a task.
      const match = /^\[([ xX])\](?: (.*))?$/.exec(content[0][1]);
      if (match) {
        checked = match[1].toLowerCase() === "x";
        content[0] = ["p", match[2] ?? ""];
      }
      return ["item", checked, content];
    }
    case "paragraph": return ["p", words(text(node))];
    case "heading": return ["heading", node.level, words(text(node))];
    case "code_block": return ["code", node.literal.replace(/\n$/, "")];
    case "thematic_break": return ["break"];
    default: throw new Error(`The frozen after-code inputs unexpectedly contain ${node.type}`);
  }
}
const input = JSON.parse(readFileSync(0, "utf8"));
if (!Array.isArray(input) || input.some((value) => typeof value !== "string")) {
  throw new Error("Expected a JSON array of Markdown strings");
}
process.stdout.write(JSON.stringify(input.map((markdown) => block(parser.parse(markdown)))));
