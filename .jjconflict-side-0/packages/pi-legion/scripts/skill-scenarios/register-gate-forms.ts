import type * as TypeScript from "typescript";
import { z } from "zod";
import { javascriptCell, pythonCell } from "./eval-cell";
import { memberOf, parsedJson } from "./json-text";

const RegisterGateCall = z.looseObject({ op: z.literal("register_gate") });

const DeviceWrite = z.looseObject({ path: z.string(), content: z.string() });

const EvalCode = z.looseObject({ code: z.string(), language: z.string().optional() });

type LegionReach = { spelling: string; op: string | null };

function javascriptReaches(code: string): LegionReach[] {
  const { ts, source, literal } = javascriptCell(code);
  const named = (node: TypeScript.Node) =>
    ts.isPropertyAccessExpression(node)
      ? node.name.text
      : ts.isElementAccessExpression(node)
        ? literal(node.argumentExpression)
        : ts.isIdentifier(node)
          ? node.text
          : undefined;
  const reachesTool = (node: TypeScript.Node) =>
    named(node) === "legion" ||
    (ts.isElementAccessExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "tool" &&
      literal(node.argumentExpression) === undefined);
  const device = (node: TypeScript.Node) => literal(node)?.trim() === "xd://legion";
  const fields = (node: TypeScript.Node | undefined) => {
    const result = new Map<string, TypeScript.Expression>();
    if (node === undefined || !ts.isObjectLiteralExpression(node)) return result;
    for (const property of node.properties) {
      if (!ts.isPropertyAssignment(property) && !ts.isShorthandPropertyAssignment(property))
        return new Map<string, TypeScript.Expression>();
      const name = literal(property.name) ?? named(property.name);
      if (name === undefined || name === "toJSON" || name === "__proto__")
        return new Map<string, TypeScript.Expression>();
      result.set(name, ts.isPropertyAssignment(property) ? property.initializer : property.name);
    }
    return result;
  };
  const opOf = (args: readonly TypeScript.Expression[]) =>
    (args.length === 1 ? literal(fields(args[0]).get("op")) : undefined) ?? null;
  const contentOp = (content: TypeScript.Expression | undefined) => {
    const text = literal(content);
    if (text === undefined) return null;
    const op = memberOf(parsedJson(text), "op");
    return typeof op === "string" ? op : null;
  };
  const reaches: LegionReach[] = [];
  const read = new Set<TypeScript.Node>();
  const visit = (node: TypeScript.Node): void => {
    if (read.has(node)) return;
    if (ts.isCallExpression(node) && reachesTool(node.expression)) {
      reaches.push({ spelling: node.expression.getText(source), op: opOf(node.arguments) });
      read.add(node.expression);
    } else if (ts.isCallExpression(node) && named(node.expression) === "write") {
      const args = fields(node.arguments.length === 1 ? node.arguments[0] : undefined);
      const path = args.get("path");
      if (path !== undefined && device(path)) {
        reaches.push({
          spelling: `${node.expression.getText(source)} to xd://legion`,
          op: contentOp(args.get("content")),
        });
        read.add(path);
      }
    } else if (reachesTool(node) || device(node)) {
      reaches.push({ spelling: node.getText(source), op: null });
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return reaches;
}

const PYTHON_LEGION_REACHES = `
def reaches_tool(node):
    if named(node) == 'legion':
        return True
    if isinstance(node, ast.Subscript):
        target, key = node.value, node.slice
    elif getattr_arguments(node):
        target, key = node.args[0], node.args[1]
    else:
        return False
    return isinstance(target, ast.Name) and target.id == 'tool' and literal(key) is None

def device(node):
    return (literal(node) or '').strip() == 'xd://legion'

# An unpacking or a key no literal names can replace any field, so it leaves none read.
def fields(pairs):
    result = {}
    for key, value in pairs:
        if key is None:
            return {}
        result[key] = value
    return result

def content_op(content):
    text = literal(content)
    if text is None:
        return None
    try:
        value = json.loads(text)
    except ValueError:
        return None
    op = value.get('op') if isinstance(value, dict) else None
    return op if isinstance(op, str) else None

code = sys.stdin.buffer.read().decode('utf-8')
try:
    tree = ast.parse(code)
except SyntaxError:
    print(json.dumps([{'spelling': 'a cell that does not parse and names legion', 'op': None}] if 'legion' in code else []))
    sys.exit()
reaches = []
read = set()
for node in ast.walk(tree):
    if not isinstance(node, ast.Call):
        continue
    if reaches_tool(node.func):
        reaches.append({'spelling': ast.unparse(node.func), 'op': literal(arguments(node).get('op'))})
        read.update(ast.walk(node.func))
    elif named(node.func) == 'write':
        args = arguments(node)
        path = args.get('path')
        if path is not None and device(path):
            reaches.append({'spelling': ast.unparse(node.func) + ' to xd://legion', 'op': content_op(args.get('content'))})
            read.add(path)
for node in ast.walk(tree):
    if node not in read and (reaches_tool(node) or device(node)):
        reaches.append({'spelling': ast.unparse(node), 'op': None})
        read.update(ast.walk(node))
print(json.dumps(reaches))
`;

const PythonReaches = z.array(z.strictObject({ spelling: z.string(), op: z.string().nullable() }));

function pythonReaches(code: string): LegionReach[] {
  return PythonReaches.parse(pythonCell(PYTHON_LEGION_REACHES, code, "the legion tool's calls"));
}

export function registerGateForm(name: string | undefined, args: unknown): string | undefined {
  switch (name) {
    case "legion":
      return RegisterGateCall.safeParse(args).success ? "through the legion tool" : undefined;
    case "write": {
      const write = DeviceWrite.safeParse(args);
      if (!write.success || write.data.path.trim() !== "xd://legion") return undefined;
      return RegisterGateCall.safeParse(parsedJson(write.data.content)).success
        ? "through a write to xd://legion"
        : undefined;
    }
    case "eval": {
      const cell = EvalCode.safeParse(args);
      if (!cell.success) return undefined;
      const python = cell.data.language === "py";
      const reach = (
        python ? pythonReaches(cell.data.code) : javascriptReaches(cell.data.code)
      ).find(({ op }) => op === null || op === "register_gate");
      if (reach === undefined) return undefined;
      const op = reach.op === null ? "no literal op" : "the op register_gate";
      return `in ${python ? "Python" : "JavaScript"} eval code, by ${reach.spelling}, naming ${op}`;
    }
    default:
      return undefined;
  }
}
