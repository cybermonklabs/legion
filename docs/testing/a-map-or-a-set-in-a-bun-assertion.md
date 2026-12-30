# A Map or a Set in a Bun assertion

Bun's `toMatchObject` compares no `Map` and no `Set` that the expected object holds, at any depth, so an assertion with a wrong one passes.
`toEqual` and `expect.objectContaining` compare both by their entries.

- To name only some keys of an object, put the part that holds the `Map` or the `Set` into `expect.objectContaining`: `expect(call).toMatchObject({ request: expect.objectContaining({ after: new Map() }) })`.

- At the top of an object, write `expect(value).toEqual(expect.objectContaining({ after: new Map() }))`.
  Inside `expect.objectContaining` each nested plain object has to match whole, so a nested one that names only some keys needs an `expect.objectContaining` of its own.
