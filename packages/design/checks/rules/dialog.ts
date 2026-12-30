import ts from "typescript";
import type { DesignRule } from "../rule";
import { bare, literal, literalText } from "../typescript";

const ROLES: Readonly<Record<string, string>> = {
  menu: "Menu",
  menuitem: "Menu",
  menuitemcheckbox: "Menu",
  menuitemradio: "Menu",
  listbox: "Select, Combobox or Listbox",
  option: "Select, Combobox or Listbox",
  dialog: "Dialog",
  alertdialog: "AlertDialog",
  tooltip: "Tooltip",
  tab: "Tabs",
  tablist: "Tabs",
  tabpanel: "Tabs",
  combobox: "Combobox or ListboxSearch",
};

type Finding = { at: ts.Node; text: string };

function checkAttribute(at: ts.Node, name: string, value: string | undefined): Finding[] {
  if (name === "popover") return [{ at, text: "popover: use Popover" }];
  if (name !== "role" || value === undefined) return [];
  for (const role of value.split(/\s+/)) {
    const control = Object.hasOwn(ROLES, role) ? ROLES[role] : undefined;
    if (control !== undefined) return [{ at, text: `role="${role}": use ${control}` }];
  }
  return [];
}

function member(node: ts.Expression): string | undefined {
  if (ts.isPropertyAccessExpression(node)) return node.name.text;
  if (ts.isElementAccessExpression(node)) return literalText(node.argumentExpression);
  return undefined;
}

function checkCall(node: ts.CallExpression): Finding[] {
  const callee = bare(node.expression);
  const name = ts.isIdentifier(callee) ? callee.text : member(callee);
  if (
    (name === "confirm" || name === "alert") &&
    (ts.isPropertyAccessExpression(callee) || ts.isElementAccessExpression(callee))
  ) {
    const receiver = bare(callee.expression);
    if (ts.isIdentifier(receiver) && receiver.text === "window") {
      const control = name === "confirm" ? "AlertDialog" : "Dialog";
      return [{ at: node, text: `window.${name}: use ${control}` }];
    }
  }

  const [first, second, third] = node.arguments;
  if (name === "setAttribute" || name === "setAttributeNS") {
    const attribute = literalText(name === "setAttribute" ? first : second);
    const value = literalText(name === "setAttribute" ? second : third);
    return attribute === undefined ? [] : checkAttribute(node, attribute, value);
  }
  if (name !== "createElement" && name !== "createElementNS") return [];
  const tag = literalText(name === "createElement" ? first : second);
  if (tag?.toLowerCase() === "dialog") return [{ at: node, text: "<dialog>: use Dialog" }];
  const attributes = second === undefined ? undefined : bare(second);
  if (
    name !== "createElement" ||
    attributes === undefined ||
    !ts.isObjectLiteralExpression(attributes)
  ) {
    return [];
  }
  return attributes.properties.flatMap((property) => {
    if (!ts.isPropertyAssignment(property)) return [];
    const name = ts.isIdentifier(property.name) ? property.name.text : literal(property.name);
    return name === undefined
      ? []
      : checkAttribute(property, name, literalText(property.initializer));
  });
}

const rule: DesignRule = {
  says: "draw the popup with the named control from @legion/design/ui instead of native popup markup or browser dialogs",
  script(node) {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      if (node.tagName.getText() === "dialog") return [{ at: node, text: "<dialog>: use Dialog" }];
    }
    if (ts.isJsxAttribute(node) && ts.isIdentifier(node.name)) {
      const { initializer } = node;
      const value =
        initializer && ts.isJsxExpression(initializer)
          ? literalText(initializer.expression)
          : literal(initializer);
      return checkAttribute(node, node.name.text, value);
    }
    if (ts.isCallExpression(node)) return checkCall(node);
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
      const name = member(bare(node.left));
      if (name !== undefined) return checkAttribute(node, name, literalText(node.right));
    }
    return [];
  },
};

export default rule;
