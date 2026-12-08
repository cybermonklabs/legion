/** Raw drawing signals and private urgency names, resolved by module rather than spelling. */
import ts from "typescript";
import { type ModuleIdentity, named, type Origin, resolved } from "./module-identity";
import type { FaultSink } from "./reporting";
import { literal, reference } from "./syntax";
import type { Part } from "./table";

export interface RawBindingContext {
  parts: Part[];
  owner: Map<string, string>;
  origin: ModuleIdentity["origin"];
  add: FaultSink;
}
export interface RawBindingRules {
  forFile(file: string): (node: ts.Node) => void;
}

export function rawBindingRules({
  parts,
  owner,
  origin,
  add,
}: RawBindingContext): RawBindingRules {
  const urgencyPart = parts.find((part) => part.part === "urgency");
  return {
    forFile(file) {
      const raw = (node: ts.Node, binding: Origin | undefined): void => {
        if (!binding || owner.has(binding.module)) return;
        for (const part of parts) {
          if (part.files.includes(file)) continue;
          if (named(part.signals, binding))
            add({
              file,
              node,
              rule: "outside-the-set",
              part: part.part,
              detail: `${binding.module}#${binding.name}`,
            });
        }
      };
      return (node) => {
        if (ts.isIdentifier(node) && reference(node)) {
          let site: ts.Node = node;
          let binding = origin(node);
          if (
            binding?.name === "*" &&
            ((ts.isPropertyAccessExpression(node.parent) && node.parent.expression === node) ||
              (ts.isElementAccessExpression(node.parent) && node.parent.expression === node))
          ) {
            site = node.parent;
            binding = origin(site);
          }
          raw(site, binding);
          const privateName = binding?.name ?? node.text;
          if (
            urgencyPart?.privateNames?.includes(privateName) &&
            !urgencyPart.files.includes(file) &&
            (!binding || owner.get(binding.module) !== "urgency")
          )
            add({
              file,
              node,
              rule: "outside-the-set",
              part: "urgency",
              detail: `private map ${privateName}`,
            });
        }
        if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node))
          raw(node, origin(node));
        if (ts.isImportTypeNode(node) && ts.isLiteralTypeNode(node.argument)) {
          const specifier = literal(node.argument.literal);
          if (specifier)
            raw(node, {
              module: resolved(file, specifier),
              name: node.qualifier?.getText().split(".")[0] ?? "*",
            });
        }
        if (
          ts.isExportDeclaration(node) &&
          node.moduleSpecifier &&
          ts.isStringLiteralLike(node.moduleSpecifier)
        ) {
          if (node.exportClause && ts.isNamedExports(node.exportClause)) {
            for (const item of node.exportClause.elements)
              raw(item, {
                module: resolved(file, node.moduleSpecifier.text),
                name: (item.propertyName ?? item.name).text,
              });
          } else {
            const module = resolved(file, node.moduleSpecifier.text);
            for (const part of parts)
              if (
                !part.files.includes(file) &&
                !owner.has(module) &&
                part.signals.some((signal) => signal.module === module)
              )
                add({
                  file,
                  node,
                  rule: "outside-the-set",
                  part: part.part,
                  detail: `re-export ${module}`,
                });
          }
        }
      };
    },
  };
}
