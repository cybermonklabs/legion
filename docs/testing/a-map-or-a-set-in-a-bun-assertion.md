# A Map or a Set in a Bun assertion

Bun's `toMatchObject` compares no `Map` and no `Set` that the expected object holds, at any depth, so an assertion with a wrong one passes.
It also writes each asymmetric matcher of the expected object, such as `expect.objectContaining`, into the value under test, so whatever reads that value afterwards reads the matcher.
`toEqual` compares a `Map` and a `Set` by their entries, also inside `expect.objectContaining`, and leaves the value as it was.

- To name only some keys, write `expect(call).toEqual(expect.objectContaining({ request: expect.objectContaining({ after: new Map() }) }))`.
  Each nested object that names only some keys needs an `expect.objectContaining` of its own.

- Keep `toMatchObject` for expected objects that hold neither a `Map` nor a `Set` nor a matcher.
