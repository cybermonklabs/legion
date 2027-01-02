#!/bin/bash
# mig.sh <db>: make <db> and run all migrations of the clone on it
set -eu
db=$1; base="$LEGION_TEST_PG_DSN"
psql "$base" -qAtc "drop database if exists $db" ; psql "$base" -qAtc "create database $db"
