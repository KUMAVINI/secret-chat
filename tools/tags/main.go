// Command tags prints the build tags for the app. They leave out every part of
// Tailscale that a chat does not need: uploading logs to Tailscale, remote
// diagnostics, file sharing, caches on disk and so on. What is not in the
// program cannot leak anything.
package main

import (
	"flag"
	"fmt"
	"slices"
	"strings"

	"tailscale.com/feature/featuretags"
)

func main() {
	forTests := flag.Bool("test", false, "print the tags for the unit tests instead")
	flag.Parse()
	keep := append([]featuretags.FeatureTag{
		"ipnbus",       // tsnet waits on it until the network is up
		"nattraversal", // direct connections through routers
		"portmapper",   // the same, with the router's help
		"useproxy",     // networks that only allow a proxy
		"ace",          // other ways to reach the coordination server
		"bakedroots",   // works with a broken Windows certificate store
		"health",       // lets the VPN notice and repair problems
		"tailnetlock",  // respect the account's own device signing
	}, featuretags.TSNetMin...)
	tags := featuretags.MinTags(keep...)
	if *forTests {
		// Tailscale's test servers do not compile without it.
		tags = slices.DeleteFunc(tags, func(t string) bool { return t == "ts_omit_syspolicy" })
	} else {
		tags = append([]string{"desktop", "production"}, tags...)
	}
	fmt.Print(strings.Join(tags, ","))
}
