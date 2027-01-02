#!/bin/bash
# usage: both.sh <clone> <new main> : test files that our change and main's commits since a81f3478b3 both touch
cd "$1"; J=813d98c1b344daab6e18397fdfc4c94577834795; O=a81f3478b34d4d3633df8fcad93d7294aec41c52
comm -12 <(git diff --name-only $O $J | sort) <(git diff --name-only $O "$2" | sort)
