#!/bin/sh
# Answers nothing on its first connection, and healthy on every later one.
mkdir "${FIRST:-/first}" 2>/dev/null && exec sleep 900
printf 'HTTP/1.1 200 OK\r\nContent-Length: 20\r\n\r\n{"status":"healthy"}'
sleep 1
