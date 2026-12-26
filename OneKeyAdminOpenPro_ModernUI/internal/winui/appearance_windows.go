package winui

import (
	"fmt"
	"strconv"
	"strings"
	"unsafe"

	"program-launch-manager/internal/config"
)

const (
	idCloseGrace = 106
	emSetSel     = 0x00B1
)

var (
	windowColor       = rgb(18, 26, 40)
	cardColor         = rgb(27, 39, 56)
	inputColor        = rgb(16, 27, 44)
	textColor         = rgb(237, 242, 250)
	mutedColor        = rgb(174, 192, 216)
	accentColor       = rgb(141, 190, 255)
	aliveColor        = rgb(137, 217, 179)
	errorColor        = rgb(255, 177, 186)
	scrollTrackColor  = rgb(23, 35, 53)
	scrollThumbColor  = rgb(104, 132, 163)
	disabledFillColor = rgb(32, 44, 62)
	disabledEdgeColor = rgb(66, 82, 106)

	procRoundRect   = gdi32.NewProc("RoundRect")
	procSelectGDI   = gdi32.NewProc("SelectObject")
	procGetStockGDI = gdi32.NewProc("GetStockObject")
	procDrawFocus   = user32.NewProc("DrawFocusRect")
)

type rowColumns struct {
	check, path, browse, uwp, status, selectProc, remove int32
}

func columnsFor(width int32) rowColumns {
	const right = 44
	return rowColumns{
		check: 27, path: 55, browse: width - right - 443, uwp: width - right - 353,
		status: width - right - 282, selectProc: width - right - 120, remove: width - right - 36,
	}
}

func parseCloseGrace(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if tail, ok := strings.CutPrefix(s, "-"); ok {
		s = tail
	} else if tail, ok := strings.CutPrefix(s, "−"); ok {
		s = tail
	}
	for _, digit := range s {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	value, err := strconv.Atoi(s)
	return value, err == nil && value <= config.MaxCloseGraceMS
}

func updateCloseGraceDraft() {
	if app.graceInput == 0 || app.graceRewriting {
		return
	}
	raw := getText(app.graceInput)
	switch value, ok := parseCloseGrace(raw); {
	case raw == "":
		// Allow clearing the edit box while replacing its value.
		app.graceDraft, app.graceRejected = "", false
	case ok:
		app.graceDraft, app.graceRejected = strconv.Itoa(value), false
	default:
		app.graceRejected = true
	}
	if raw == app.graceDraft {
		return
	}
	app.graceRewriting = true
	defer func() { app.graceRewriting = false }()
	setText(app.graceInput, app.graceDraft)
	end := uintptr(len(app.graceDraft))
	procSendMessage.Call(app.graceInput, emSetSel, end, end)
}

// Commit on focus loss or before using/saving the setting. A partly typed
// value must not replace the last valid setting just before it turns invalid.
func applyCloseGrace() bool {
	grace, valid := parseCloseGrace(getText(app.graceInput))
	if !valid || app.graceRejected {
		return false
	}
	if grace != app.cfg.CloseGraceMS {
		app.cfg.CloseGraceMS = grace
		markAutoSaveDirty()
	}
	return true
}

func showCloseGraceError(hwnd uintptr) {
	message(hwnd, fmt.Sprintf("关闭等待只接受 0–%d 的整数（毫秒）。上次有效设置未更改。", config.MaxCloseGraceMS), appName)
}

func invalidateDashboard(hwnd uintptr) {
	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	rc.Bottom = min(rc.Bottom, rowStartY)
	procInvalidateRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)), 0)
}

func paintDashboard(hwnd, hdc uintptr) {
	if hdc == 0 {
		return
	}
	var client rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&client)))
	w := client.Right
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&client)), app.bgBrush)

	accent := createSolidBrush(accentColor)
	defer procDeleteObject.Call(accent)
	fillRounded(hdc, rect{18, 18, 22, 44}, accent, 4)
	label(hdc, app.titleFont, rect{32, 9, w - 260, 36}, "程序启动管理器", textColor, 0)
	label(hdc, app.font, rect{33, 36, w - 260, 57}, "一处管理常用程序的启动、运行状态和关闭", mutedColor, 0)

	enabled := 0
	for _, item := range app.cfg.Programs {
		if item.Enabled {
			enabled++
		}
	}
	const alignRight = 2
	label(hdc, app.font, rect{w - 240, 17, w - 25, 41}, fmt.Sprintf("已启用 %d / %d 项", enabled, len(app.cfg.Programs)), accentColor, alignRight)
	fillRounded(hdc, rect{18, 62, w - 18, 158}, app.panelBrush, 16)
	label(hdc, app.font, rect{34, 117, 175, 145}, "设置  ·  关闭等待", textColor, 0)
	hint, hintColor := fmt.Sprintf("毫秒   ·   0 = 立即强制关闭   ·   默认 %d", config.DefaultCloseGraceMS), mutedColor
	if _, ok := parseCloseGrace(getText(app.graceInput)); !ok || app.graceRejected {
		hint, hintColor = fmt.Sprintf("仅接受 0–%d 的整数；请重新输入", config.MaxCloseGraceMS), errorColor
	}
	label(hdc, app.font, rect{254, 116, w - 32, 146}, hint, hintColor, 0)

	c := columnsFor(w)
	label(hdc, app.font, rect{c.path, 164, c.browse - 8, rowStartY}, "程序路径", mutedColor, 0)
	label(hdc, app.font, rect{c.uwp, 164, c.status - 8, rowStartY}, "类型", mutedColor, 0)
	label(hdc, app.font, rect{c.status, 164, c.selectProc - 8, rowStartY}, "运行状态", mutedColor, 0)
	label(hdc, app.font, rect{c.selectProc, 164, w - 44, rowStartY}, "管理", mutedColor, 0)

	if len(app.cfg.Programs) == 0 {
		fillRounded(hdc, rect{18, rowStartY + 8, w - 18, rowStartY + 122}, app.panelBrush, 16)
		label(hdc, app.titleFont, rect{32, rowStartY + 24, w - 32, rowStartY + 62}, "还没有添加程序", textColor, DT_CENTER)
		label(hdc, app.font, rect{32, rowStartY + 62, w - 32, rowStartY + 95}, "点击「添加程序」，然后选择要管理的程序。", mutedColor, DT_CENTER)
	}
	for i, row := range app.rows {
		if row.visible {
			y := rowStartY + int32(i)*rowHeight
			fillRounded(hdc, rect{18, y + 1, w - 34, y + rowHeight - 5}, app.panelBrush, 12)
		}
	}
}

func label(hdc, font uintptr, bounds rect, text string, color uint32, align uintptr) {
	old, _, _ := procSelectGDI.Call(hdc, font)
	defer procSelectGDI.Call(hdc, old)
	procSetBkMode.Call(hdc, TRANSPARENT)
	procSetTextColor.Call(hdc, uintptr(color))
	const endEllipsis = 0x8000
	procDrawText.Call(hdc, uintptr(unsafe.Pointer(utf16Ptr(text))), ^uintptr(0), uintptr(unsafe.Pointer(&bounds)), align|DT_VCENTER|DT_SINGLELINE|endEllipsis)
}

func fillRounded(hdc uintptr, bounds rect, brush uintptr, radius int32) {
	pen, _, _ := procGetStockGDI.Call(8) // NULL_PEN
	oldPen, _, _ := procSelectGDI.Call(hdc, pen)
	oldBrush, _, _ := procSelectGDI.Call(hdc, brush)
	procRoundRect.Call(hdc, uintptr(bounds.Left), uintptr(bounds.Top), uintptr(bounds.Right), uintptr(bounds.Bottom), uintptr(radius), uintptr(radius))
	procSelectGDI.Call(hdc, oldBrush)
	procSelectGDI.Call(hdc, oldPen)
}
