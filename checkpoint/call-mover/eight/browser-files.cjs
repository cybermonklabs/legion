// Counts the uses of the input's routes in the browser tests, from the TypeScript syntax tree.
const ts = require("/opt/language-servers/node_modules/typescript");
const fs = require("fs"), path = require("path");
const [root, inputFile] = process.argv.slice(2);
const routes = JSON.parse(fs.readFileSync(inputFile, "utf8")).routes.map((r) => r.split(" ")[1]);
const unique = [...new Set(routes)];
const HOLE = "\u0000";
const matches = (route, address) => {
  const a = route.split("/"), b = address.split("/");
  return a.length === b.length && a.every((s, i) => s === b[i] || (s.startsWith("{") ? b[i] !== "" : b[i] === HOLE && false));
};
const ends = new Set(unique.map((r) => "/" + r.split("/").slice(4).filter((s) => !s.startsWith("{")).join("/")).filter((e) => e !== "/"));
function textOf(node) {
  if (ts.isStringLiteralLike(node)) return node.text;
  if (ts.isTemplateExpression(node)) return node.head.text + node.templateSpans.map((s) => HOLE + s.literal.text).join("");
  if (ts.isRegularExpressionLiteral(node)) return node.text.replace(/^\/|\/[a-z]*$/g, "").replaceAll("\\/", "/").replace(/\[\^[^\]]*\][+*]|\.[+*]|\\d\+|\(\?:[^)]*\)|\([^)]*\)/g, HOLE).replace(/[$^]/g, "");
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const l = textOf(node.left), r = textOf(node.right);
    return l === undefined && r === undefined ? undefined : (l ?? HOLE) + (r ?? HOLE);
  }
  return undefined;
}
function versionOf(text) {
  const at = text.search(/\/api\/v[12]\//);
  if (at >= 0) {
    const address = text.slice(at).split(/[?#\s"]/)[0].replace(/\/$/, "").replace(/\*+/g, HOLE);
    return unique.some((r) => matches(r, address)) ? address.slice(5, 7) : undefined;
  }
  if (!text.startsWith("/") && !text.startsWith(HOLE) && !text.startsWith("*")) return undefined;
  const last = text.split(/[?#\s]/)[0].split("/").slice(-1)[0];
  return ends.has("/" + last) && text.split("/").length <= 4 ? "either" : undefined;
}
const pageCalls = /^(waitForResponse|waitForRequest|waitForEvent|route|unroute|routeWebSocket|on|once|off)$/;
const sendCalls = /^(fetch|request|requestResponse|send|get|getAnswering|post|put|putAnswering|patch|del|delete|postHook|head)$/;
const files = [];
(function walk(dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    if (e.isDirectory()) { if (!/^(__recordings__|__screenshots__|node_modules)$/.test(e.name)) walk(path.join(dir, e.name)); }
    else if (/\.tsx?$/.test(e.name)) files.push(path.join(dir, e.name));
  }
})(root);
files.sort();
const perFile = {}, counts = {}, seenFiles = {}, rest = {}, helperNames = new Set();
const add = (folder, version, kind, file) => {
  const k = `${folder}\t${version}\t${kind}`;
  counts[k] = (counts[k] ?? 0) + 1;
  (seenFiles[k] ??= new Set()).add(file);
};
const trees = files.map((file) => [file, ts.createSourceFile(file, fs.readFileSync(file, "utf8"), ts.ScriptTarget.Latest, true)]);
const nameOf = (call) => ts.isPropertyAccessExpression(call.expression) ? call.expression.name.text : ts.isIdentifier(call.expression) ? call.expression.text : "";
// Functions of the tests that stand around a request of the page, or send one, by what they call.
const around = {}, sending = {};
const declare = (name, body, own) => {
  let page = false, sends = false;
  const look = (n) => {
    if (ts.isCallExpression(n)) {
      const called = nameOf(n);
      if (pageCalls.test(called) || around[called] && !sending[called]) page = true;
      else if (sendCalls.test(called) || sending[called]) sends = true;
    }
    if (ts.isPropertyAccessExpression(n) && /^(url|pathname)$/.test(n.name.text)) page = true;
    ts.forEachChild(n, look);
  };
  look(body);
  if (page) around[name] = true; else if (sends) sending[name] = true;
};
for (let i = 0; i < 3; i++) for (const [, tree] of trees) {
  const visit = (n) => {
    if (ts.isFunctionDeclaration(n) && n.name && n.body) declare(n.name.text, n.body);
    if (ts.isVariableDeclaration(n) && ts.isIdentifier(n.name) && n.initializer && (ts.isArrowFunction(n.initializer) || ts.isFunctionExpression(n.initializer))) declare(n.name.text, n.initializer.body);
    ts.forEachChild(n, visit);
  };
  visit(tree);
}
function useOf(node, tree, depth) {
  let kind = "", first = "";
  for (let n = node; n.parent; n = n.parent) {
    const p = n.parent;
    if (ts.isBinaryExpression(p) && /\.url\(\)|pathname|\.url\b/.test(p.getText(tree))) return ["page"];
    if (ts.isCallExpression(p) && p.expression !== n) {
      const called = nameOf(p);
      first ||= called;
      if (pageCalls.test(called)) return ["page"];
      if (!kind && (sendCalls.test(called) || sending[called])) kind = "sent";
      if (!kind && around[called]) kind = "page";
    }
    if (ts.isNewExpression(p) && p.expression.getText(tree) === "URL") continue;
    if (!kind && depth === 0 && ts.isVariableDeclaration(p) && ts.isIdentifier(p.name) && p.initializer === n) {
      const scope = p.parent.parent.parent, found = [];
      const look = (m) => {
        if (ts.isIdentifier(m) && m.text === p.name.text && m !== p.name && !(ts.isPropertyAccessExpression(m.parent) && m.parent.name === m)) found.push(useOf(m, tree, 1)[0]);
        ts.forEachChild(m, look);
      };
      look(scope);
      for (const k of ["page", "sent"]) if (found.includes(k)) return [k];
      return ["rest", "a variable"];
    }
    if (ts.isBlock(p)) break;
  }
  return [kind || "rest", first || ts.SyntaxKind[node.parent.kind]];
}
for (const [file, tree] of trees) {
  const name = path.relative(root, file), folder = path.dirname(name);
  const visit = (node) => {
    const text = textOf(node);
    const version = text === undefined ? undefined : versionOf(text);
    if (version === undefined) { ts.forEachChild(node, visit); return; }
    let [kind, first] = useOf(node, tree, 0);
    let top = "";
    for (let n = node; n.parent; n = n.parent) if (ts.isFunctionDeclaration(n) && n.parent === tree) top = n.name?.text ?? "";
    if (version === "either" && kind !== "page") return;
    if (name === "api.ts") { if (top) helperNames.add(top); kind = "helper"; }
    if (/^fake/.test(folder)) kind = "stand-in";
    if (kind === "rest") rest[first] = (rest[first] ?? 0) + 1;
    add(folder, version, kind, name);
    (perFile[name] ??= {})[kind] = (perFile[name][kind] ?? 0) + 1;
  };
  visit(tree);
}
const calls = {};
for (const [file, tree] of trees) {
  const name = path.relative(root, file);
  const visit = (n) => { if (ts.isCallExpression(n) && helperNames.has(nameOf(n)) && name !== "api.ts") calls[name] = (calls[name] ?? 0) + 1; ts.forEachChild(n, visit); };
  visit(tree);
}
console.log(JSON.stringify({ files: perFile, helpers: [...helperNames].sort(), calls }));
