package main

import (
	"errors"
	"os"
	"strings"
)

func resolveBrowserConfig(flags *rootFlags) (configFile, string, error) {
	host := flags.browserHost
	if host == "" {
		host = os.Getenv("SCRAPFLY_BROWSER_HOST")
	}
	cfg, err := resolveClientConfig(flags, host == "")
	if err != nil {
		return cfg, "", err
	}
	if host != "" || cfg.Host == "" {
		return cfg, host, nil
	}
	api := strings.TrimRight(cfg.Host, "/")
	if strings.EqualFold(api, defaultAPIHost) || strings.EqualFold(api, defaultAPIHost+":443") {
		return cfg, "", nil
	}
	return cfg, "", errors.New("custom API host requires --browser-host or SCRAPFLY_BROWSER_HOST")
}
