package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

const defaultBrowserHost = "browser.scrapfly.io"

// isLocalHost reports whether rawURL, with or without a scheme, names a loopback address or a local domain.
func isLocalHost(rawURL string) (bool, error) {
	if !strings.Contains(rawURL, "://") {
		rawURL = "http://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false, err
	}
	name := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback(), nil
	}
	for _, domain := range []string{"localhost", "home", "test"} {
		if strings.HasSuffix("."+name, "."+domain) {
			return true, nil
		}
	}
	return false, nil
}

// resolveBrowserConfig returns the stored configuration and the Cloud Browser host, empty for the default one.
func resolveBrowserConfig(flags *rootFlags) (configFile, string, error) {
	host := flags.browserHost
	if host == "" {
		host = os.Getenv("SCRAPFLY_BROWSER_HOST")
	}
	cfg, err := resolveClientConfig(flags, host == "")
	if err != nil {
		if cfg.APIKey == "" {
			return cfg, "", err
		}
		fmt.Fprintf(os.Stderr, "[browser] configuration not read (%v): using %s\n", err, defaultBrowserHost)
		return cfg, "", nil
	}
	if host != "" || cfg.Host == "" {
		return cfg, host, nil
	}
	api := strings.TrimRight(cfg.Host, "/")
	if strings.EqualFold(api, defaultAPIHost) || strings.EqualFold(api, defaultAPIHost+":443") {
		return cfg, "", nil
	}
	local, err := isLocalHost(api)
	if err != nil {
		return cfg, "", errors.New("invalid API host: set it with --host or SCRAPFLY_API_HOST, or give --browser-host or SCRAPFLY_BROWSER_HOST")
	}
	if local {
		return cfg, "", errors.New("local API host requires --browser-host or SCRAPFLY_BROWSER_HOST")
	}
	fmt.Fprintf(os.Stderr, "[browser] custom API host: using %s, set --browser-host or SCRAPFLY_BROWSER_HOST for another\n", defaultBrowserHost)
	return cfg, "", nil
}
