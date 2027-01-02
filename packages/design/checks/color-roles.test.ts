import { expect, test } from "bun:test";
import { colorRoles, rolesReadIn } from "./color-roles";

const roles = colorRoles(`
@theme {
  --color-border: #eee;
  --color-border-choice: #777;
  --color-text: #111;
  --color-attention-text: #850;
  --color-primary: #06c;
  --color-on-primary: #fff;
  --color-accent: #09f;
  --spacing-indent: 28px;
}
@media (prefers-color-scheme: dark) {
  :root {
    --color-text: #eee;
  }
}`);

test("the roles are the theme's colours, each once", () => {
  expect(roles).toEqual([
    "border",
    "border-choice",
    "text",
    "attention-text",
    "primary",
    "on-primary",
    "accent",
  ]);
});

test.each([
  ["border-border-choice", ["border-choice"]],
  ["border-t-border", ["border"]],
  ["text-attention-text", ["attention-text"]],
  ["text-on-primary", ["on-primary"]],
  ["hover:bg-primary/90", ["primary"]],
  ["not-aria-disabled:hover:ring-accent", ["accent"]],
  ["[background-image:linear-gradient(var(--color-text)_40%,transparent)]", ["text"]],
  ["bg-(--color-accent)", ["accent"]],
  ["text-sm border-t border-text-x", []],
  ["content-[attr(data-text)]", []],
  ["data-design-accent", []],
])("%s reads the roles %j", (classes, read) => {
  expect(rolesReadIn(classes, roles)).toEqual(read);
});
