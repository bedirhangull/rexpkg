// Command rexpkg installs Rex plugins listed in the community registry.
package main

import (
	"fmt"
	"os"

	"github.com/bedirhangull/rexpkg/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := cli.Run(os.Args[1:], version); err != nil {
		fmt.Fprintln(os.Stderr, "rexpkg:", err)
		os.Exit(1)
	}
}
