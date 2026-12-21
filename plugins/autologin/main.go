package main

import (
	"cmp"
	"net/netip"

	"getarcane.dev/types/v3/plugin"
)

func main() {
	plugin.Register(plugin.Plugin{
		ID:      "autologin",
		Name:    "Auto-login",
		Version: "1.0.0",
		Description: "Sign visitors into a shared demo account.\n\n" +
			"**Manager setup**\n\nSet one of these before enabling sign-in.\n\n" +
			"- `ARCANE_PLUGIN_AUTOLOGIN_SECRET` — the account password\n" +
			"- `ARCANE_PLUGIN_AUTOLOGIN_SECRET_FILE` — the path to a password file\n\n" +
			"**Use only in isolated test environments.**",
		Hooks: plugin.Hooks{On: map[string]plugin.Handler{"auth.signIn": signIn}},
	})
}

func signIn(ctx plugin.Context) error {
	secret, _ := ctx.Params["secret"].(string)
	if secret == "" {
		return nil
	}
	if raw := ctx.Config["allowedNetwork"]; raw != nil && raw != "" {
		cidr, _ := raw.(string)
		ip, _ := ctx.Params["ip"].(string)
		network, err := netip.ParsePrefix(cidr)
		addr, parseErr := netip.ParseAddr(ip)
		if remote, portErr := netip.ParseAddrPort(ip); portErr == nil {
			addr, parseErr = remote.Addr(), nil
		}
		if err != nil || parseErr != nil || !network.Contains(addr.Unmap()) {
			return nil
		}
	}
	username, _ := ctx.Config["username"].(string)
	ctx.Result["username"] = cmp.Or(username, "arcane")
	ctx.Result["password"] = secret
	return nil
}
