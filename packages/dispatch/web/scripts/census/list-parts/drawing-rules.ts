/** View frames and controls, mark drawings, labels composition and part/form definitions. */
import ts from "typescript";
import { unwrapped } from "../syntax";
import { type ModuleIdentity, moduleKey } from "./module-identity";
import type { FaultSink } from "./reporting";
import {
  attribute,
  expressionOf,
  intrinsic,
  literal,
  literalPieces,
  opening,
  returned,
  walk,
} from "./syntax";
import type { Part } from "./table";

export interface DrawingContext {
  parts: Part[];
  owner: Map<string, string>;
  origin: ModuleIdentity["origin"];
  add: FaultSink;
}
export interface DrawingFile {
  file: string;
  isView: boolean;
}
export interface DrawingRules {
  forFile(context: DrawingFile): (node: ts.Node) => void;
}

function labelsArray(input: ts.Expression): boolean {
  let node = unwrapped(input);
  for (;;) {
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken &&
      ts.isArrayLiteralExpression(unwrapped(node.right)) &&
      (unwrapped(node.right) as ts.ArrayLiteralExpression).elements.length === 0
    )
      node = unwrapped(node.left);
    else if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      ["slice", "filter", "concat"].includes(node.expression.name.text)
    )
      node = unwrapped(node.expression.expression);
    else break;
  }
  const name = ts.isIdentifier(node)
    ? node.text
    : ts.isPropertyAccessExpression(node)
      ? node.name.text
      : "";
  return name === "labels" || name.endsWith("Labels");
}

export function drawingRules({ parts, owner, origin, add }: DrawingContext): DrawingRules {
  const byPart = new Map(parts.map((part) => [part.part, part]));
  const labelsPart = byPart.get("labels");
  return {
    forFile({ file, isView }) {
      return (node) => {
        if (opening(node)) {
          const tag = node.tagName.getText();
          const binding = origin(node.tagName);
          const attr = (name: string) => expressionOf(attribute(node, name));
          if (isView) {
            if (
              intrinsic(tag) &&
              /(?:^|[\s:])overflow-(?:y-)?auto(?:\s|$)/.test(literalPieces(attr("className")))
            )
              add({
                file,
                node: attribute(node, "className") ?? node,
                rule: "view-draws-frame",
                part: "list-frame",
                detail: `intrinsic ${tag} scroll frame`,
              });
            if (
              tag === "ViewportAnchor" ||
              (binding?.module === "features/shell/ViewportAnchor" &&
                binding.name === "ViewportAnchor")
            ) {
              add({
                file,
                node,
                rule: "view-draws-frame",
                part: "list-frame",
                detail: "JSX ViewportAnchor",
              });
              add({
                file,
                node,
                rule: "outside-the-set",
                part: "list-frame",
                detail: "JSX ViewportAnchor",
              });
            }
            if (
              (intrinsic(tag) &&
                ((tag === "input" && literal(attr("type")) !== "checkbox") || tag === "select")) ||
              ["combobox", "listbox", "searchbox", "menu"].includes(literal(attr("role")))
            )
              add({
                file,
                node,
                rule: "view-draws-control",
                part: "controls",
                detail: `JSX ${tag}`,
              });
          }
          for (const part of parts) {
            if (part.files.includes(file)) continue;
            const drawing = part.drawing ?? [];
            if (drawing.includes("time") && tag === "time")
              add({
                file,
                node,
                rule: "outside-the-set",
                part: part.part,
                detail: "intrinsic <time>",
              });
            if (
              drawing.includes("claim-actor") &&
              binding?.module === "features/refs/AgentName" &&
              binding.name === "AgentName"
            ) {
              const actor = attr("actor");
              let claim = false;
              if (actor)
                walk(actor, (child) => {
                  if (ts.isPropertyAccessExpression(child) && child.name.text === "actor") {
                    const parent = unwrapped(child.expression);
                    if (
                      (ts.isIdentifier(parent) && parent.text === "claim") ||
                      (ts.isPropertyAccessExpression(parent) && parent.name.text === "claim")
                    )
                      claim = true;
                  }
                });
              if (claim)
                add({
                  file,
                  node,
                  rule: "outside-the-set",
                  part: part.part,
                  detail: "AgentName actor={claim.actor}",
                });
            }
            if (
              drawing.includes("capped-labels") &&
              binding?.module === "components/CappedGroup" &&
              binding.name === "CappedGroup" &&
              literal(attr("name")) === "labels"
            )
              add({
                file,
                node,
                rule: "outside-the-set",
                part: part.part,
                detail: 'CappedGroup name="labels"',
              });
            if (drawing.includes("data-header-label") && attribute(node, "data-header-label"))
              add({
                file,
                node,
                rule: "outside-the-set",
                part: part.part,
                detail: "data-header-label attribute",
              });
            if (
              drawing.includes("chip-shape") &&
              binding &&
              (owner.get(binding.module) === "labels" ||
                binding.module === "features/issue/IssueLabels")
            ) {
              for (const prop of node.attributes.properties)
                if (
                  ts.isJsxAttribute(prop) &&
                  (prop.name.getText().endsWith("ClassName") ||
                    (prop.name.getText() === "className" && binding.name !== "LabelsGroup"))
                )
                  add({
                    file,
                    node: prop,
                    rule: "outside-the-set",
                    part: part.part,
                    detail: `${binding.name} ${prop.name.getText()}`,
                  });
            }
          }
        }
        if (ts.isCallExpression(node)) {
          const binding = origin(node.expression);
          if (
            isView &&
            binding &&
            owner.get(binding.module) === "age" &&
            ["compactAgeWords", "relativeTimeLabel", "ageWords"].includes(binding.name)
          )
            add({
              file,
              node,
              rule: "view-draws-age-words",
              part: "age",
              detail: `${binding.name}()`,
            });
          if (
            ts.isPropertyAccessExpression(node.expression) &&
            node.expression.name.text === "map" &&
            labelsArray(node.expression.expression) &&
            !labelsPart?.files.includes(file) &&
            labelsPart?.drawing?.includes("labels-map")
          ) {
            const callback = node.arguments[0];
            if (callback && (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback))) {
              for (const result of returned(callback))
                walk(result, (child) => {
                  if (opening(child)) {
                    const tag = child.tagName.getText();
                    const originOfTag = origin(child.tagName);
                    if (
                      intrinsic(tag) ||
                      (originOfTag?.module === "components/Pill" &&
                        originOfTag.name === "LabelPill")
                    )
                      add({
                        file,
                        node: child,
                        rule: "outside-the-set",
                        part: "labels",
                        detail: `private labels map <${tag}>`,
                      });
                  }
                });
            }
          }
        }
        if (
          (ts.isPropertySignature(node) || ts.isPropertyDeclaration(node)) &&
          node.name &&
          (literal(node.name) || node.name.getText()) === "chipClassName" &&
          !labelsPart?.files.includes(file) &&
          labelsPart?.drawing?.includes("chip-shape")
        )
          add({
            file,
            node,
            rule: "outside-the-set",
            part: "labels",
            detail: "restored chipClassName property",
          });
        if (
          (ts.isJsxAttribute(node) ||
            ((ts.isPropertyAssignment(node) ||
              ts.isShorthandPropertyAssignment(node) ||
              ts.isMethodDeclaration(node)) &&
              ts.isObjectLiteralExpression(node.parent))) &&
          node.name
        ) {
          const key = literal(node.name) || node.name.getText();
          if (key === "data-list-part" || key === "data-list-form") {
            let marker = ts.isJsxAttribute(node)
              ? literal(expressionOf(node))
              : ts.isPropertyAssignment(node)
                ? literal(node.initializer)
                : "";
            if (key === "data-list-form") {
              const container = node.parent;
              const props = ts.isJsxAttributes(container)
                ? container.properties
                : ts.isObjectLiteralExpression(container)
                  ? container.properties
                  : [];
              for (const prop of props)
                if (
                  (ts.isJsxAttribute(prop) || ts.isPropertyAssignment(prop)) &&
                  (literal(prop.name) || prop.name.getText()) === "data-list-part"
                )
                  marker = ts.isJsxAttribute(prop)
                    ? literal(expressionOf(prop))
                    : literal(prop.initializer);
            }
            const own = owner.get(moduleKey(file));
            if (!own || (marker !== "" && marker !== own))
              add({
                file,
                node,
                rule: "marker-outside-part",
                part: byPart.has(marker)
                  ? marker
                  : (own ?? parts.find((part) => part.forms.includes(marker))?.part ?? "unknown"),
                detail: key,
              });
          }
        }
      };
    },
  };
}
