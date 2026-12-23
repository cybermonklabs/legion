---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

A `410 ARTIFACT_DELETED` answer carries `Cache-Control: no-store`, because HTTP lets a browser cache a `410` that carries no cache header.
