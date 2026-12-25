// MonitorBar manages an external monitor from the macOS menu bar: inputs and
// volume over the HyperOS LAN API, hardware/software brightness and warmth,
// refresh rates, and DDC/CI controls.
//
//	MonitorBar                        run, panel opens on first launch
//	MonitorBar --show                 run and open the panel
//	MonitorBar --toggle               toggle the running panel
//	MonitorBar --probe                print what it can see and control, then exit
//	MonitorBar --open-at-login on|off start at login or not, then exit
//	MonitorBar --input DP             switch input port (forwards to running app or runs directly)
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/egoist/mygo"
)

func main() {
	useSystemLanguage(systemLocale())
	opts, err := parseCLI(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "MonitorBar: %v\n\n%s\n", err, usageText())
		os.Exit(2)
	}
	if opts.help {
		fmt.Println(usageText())
		return
	}
	if opts.version {
		fmt.Println("MonitorBar " + appVersion)
		return
	}
	if opts.probe {
		probe()
		return
	}

	// Render the compact menu bar flyout via CPU-backed CALayer on macOS so
	// opening/closing the popover never creates or tears down a CAMetalLayer
	// swapchain (which can cause WindowServer/DCP to flicker high-refresh
	// HDMI/VRR displays or momentarily bypass custom gamma LUTs).
	if os.Getenv("MYGO_GPU") == "" {
		_ = os.Setenv("MYGO_GPU", "0")
	}
	mygo.App.SetName("MonitorBar")

	if opts.openAtLogin != nil {
		setOpenAtLogin(*opts.openAtLogin)
		return
	}
	if !mygo.App.RequestSingleInstanceLock() {
		// Forwarded to the running instance via OnSecondInstance.
		return
	}
	if opts.hasControlActions() && !opts.show {
		if err := runHeadlessActions(opts); err != nil {
			fmt.Fprintf(os.Stderr, "MonitorBar: %v\n", err)
			os.Exit(1)
		}
		return
	}

	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.OnWindowAllClosed(func() {}) // the panel is the only window: keep running as it closes
	a := &app{initialOpts: opts}
	mygo.App.WhenReady(func() { a.ready(opts.show) })
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// setOpenAtLogin is a command: the login item needs the app's event loop,
// so it runs one, changes the setting, reports it and quits.
func setOpenAtLogin(on bool) {
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.WhenReady(func() {
		if err := mygo.App.SetOpenAtLogin(on); err != nil {
			fmt.Println(tr("开机自启设置失败:", "Open at login failed:"), err)
		}
		fmt.Println(tr("开机自启:", "Open at login:"), map[bool]string{true: tr("已开启", "on"), false: tr("已关闭", "off")}[mygo.App.OpenAtLogin()])
		mygo.App.Quit()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
