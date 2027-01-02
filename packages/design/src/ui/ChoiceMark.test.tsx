import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { ChoiceMark } from "./ChoiceMark";

test("the marks of one question are native choices: they share a name, belong to the form they name and take their caller's label", () => {
  const chosen: string[] = [];
  render(
    <>
      <form data-testid="answer" id="answer" />
      {["Ship", "Hold"].map((option) => (
        <label htmlFor={option} key={option}>
          <ChoiceMark
            defaultChecked={option === "Ship"}
            form="answer"
            id={option}
            name="question"
            onChange={() => chosen.push(option)}
            type="radio"
            value={option}
          />
          <strong>{option}</strong> the release
        </label>
      ))}
    </>
  );
  const form = screen.getByTestId<HTMLFormElement>("answer");
  const read = () => new FormData(form).getAll("question");
  expect(read()).toEqual(["Ship"]);
  fireEvent.click(screen.getByText("Hold"));
  expect(chosen).toEqual(["Hold"]);
  expect(read()).toEqual(["Hold"]);
  expect(screen.getByRole<HTMLInputElement>("radio", { name: "Ship the release" }).checked).toBe(
    false
  );
});

test("a mark of a question that takes several answers is a checkbox", () => {
  render(<ChoiceMark aria-label="Ship" size="small" type="checkbox" />);
  const mark = screen.getByRole<HTMLInputElement>("checkbox", { name: "Ship" });
  fireEvent.click(mark);
  expect(mark.checked).toBe(true);
});
