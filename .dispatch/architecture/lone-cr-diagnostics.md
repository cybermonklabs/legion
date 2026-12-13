---
title: Lone carriage return diagnostics
parent: envoy
paths: [packages/envoy/internal/lonecr]
---

The shared lone-carriage-return rule for identifier diagnostics and display text.
It detects a carriage return that no line feed follows, supplies the fixed diagnostic words, and converts a lone carriage return to a line feed without changing CRLF pairs.
