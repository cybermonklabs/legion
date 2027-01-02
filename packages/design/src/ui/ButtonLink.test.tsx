import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import type { ComponentPropsWithRef } from "react";
import { Button } from "./Button";
import { ButtonLink } from "./ButtonLink";

function RouterLink({ to, children, ...props }: ComponentPropsWithRef<"a"> & { to: string }) {
  return (
    <a {...props} href={`/app${to}`}>
      {children}
    </a>
  );
}

test("a link drawn as a button has the button's look and stays a link", () => {
  render(
    <>
      <Button variant="primary">Save</Button>
      <ButtonLink href="/start" variant="primary">
        Sign in
      </ButtonLink>
    </>
  );
  const link = screen.getByRole("link", { name: "Sign in" });
  expect(link.getAttribute("href")).toBe("/start");
  expect(link.className).toBe(screen.getByRole("button", { name: "Save" }).className);
  expect(link.hasAttribute("data-design-focus")).toBe(true);
});

test("a router's link takes the same look and keeps its own address", () => {
  render(
    <ButtonLink render={<RouterLink to="/inbox" />} variant="primary">
      Back to inbox
    </ButtonLink>
  );
  const link = screen.getByRole("link", { name: "Back to inbox" });
  expect(link.getAttribute("href")).toBe("/app/inbox");
  expect(link.classList.contains("bg-primary")).toBe(true);
});
