package main

import "os"

func init() { os.Remove("/nonexistent/legion-quality-control") }
