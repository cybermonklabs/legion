#!/usr/bin/env python3
"""Gives the route tour of a tree what the measurement needs of it. usage: fixtures.py <the tour's fixtures> <result>

Each tree gets its projects from the pack. A tree whose tour takes no options also gets newRouteTourOn.
"""
import sys

text = open(sys.argv[1]).read()


def put(old, new):
    global text
    if text.count(old) != 1:
        sys.exit(f"FAILED: {sys.argv[1]} holds {text.count(old)} times, want once: {old!r}")
    text = text.replace(old, new)


head = "func (tour *routeTour) project(t *testing.T) string {\n"
put(head, head + "\tif key := writeTimesProject(); key != \"\" {\n\t\treturn key\n\t}\n")
if "func newRouteTourOn(" not in text:
    head = "func newRouteTour(t *testing.T) *routeTour {\n"
    put(head, head + "\treturn newRouteTourOn(t, testServerOptions{})\n}\n\nfunc newRouteTourOn(t *testing.T, options testServerOptions) *routeTour {\n")
    head = "newRegisteredTestServer(t, testServerOptions{\n"
    put(head, head + "\t\tstore: options.store, settle: options.settle,\n")
    put("tracer:                   statements,\n", "tracer: options.tracer,\n")
open(sys.argv[2], "w").write(text)
