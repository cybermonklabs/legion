Items with words whose sublist's first item opens with a block, tight and then spread.

- P
  - ```
    x
    ```
- Q

Next.

1. P
   1. > q
2. Q

Next.

- P
  - # h
- Q

Next.

- P
  - ***
- Q

Next.

- P
  - | a | b |
    | :- | :- |
    | c | d |
- Q

Next.

- P
  - :::callout{#c1 kind="note" title="T"}
    Body.
    :::
- Q

Next.

- P
  - [^a]: note
- Q[^a]

Next.

- P
  - ```
    x
    ```

    y
- Q

Next.

1. P
   1. > q

      y
2. Q

Next.

- P
  - # h

    y
- Q

Next.

1. P
   1. ***

      y
2. Q

Next.

- P
  - | a | b |
    | :- | :- |
    | c | d |

    y
- Q

Next.

- P
  - :::callout{#c2 kind="note" title="T"}
    Body.
    :::

    y
- Q

Next.

- P
  - [^b]: note

    y
- Q[^b]
