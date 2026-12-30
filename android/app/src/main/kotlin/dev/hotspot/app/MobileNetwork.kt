package dev.hotspot.app

import android.content.Context
import android.os.Build
import android.telephony.TelephonyCallback
import android.telephony.TelephonyDisplayInfo
import android.telephony.TelephonyManager
import androidx.annotation.RequiresApi

/**
 * The mobile network's generation as the phone's own status bar names it, followed while mobile data is shared.
 *
 * Most 5G networks work beside 4G: the phone stays connected to a 4G cell and adds a 5G one when there is traffic.
 * The signal strengths name the 5G cell only while it is in use, so a phone that shows 5G all the time would be
 * called 4G in every pause.
 */
object MobileNetwork {
  /** "5G" or "4G"; null when Android has not said, or it is an older network. */
  @Volatile
  var generation: String? = null
    private set

  // Android keeps no strong hold on a callback, so this one is kept here. Typed as Any: the class is new in Android 12.
  @Volatile
  private var callback: Any? = null

  fun start(context: Context) {
    stop(context)
    if (Build.VERSION.SDK_INT < 31) return
    val telephony = context.getSystemService(TelephonyManager::class.java) ?: return
    val listener = Listener()
    // A device without a mobile radio may refuse; the signal strengths are the answer then.
    callback = listener // before Android is asked: its first answer comes at once
    runCatching { telephony.registerTelephonyCallback(context.mainExecutor, listener) }.onFailure { callback = null }
  }

  fun stop(context: Context) {
    val old = callback
    callback = null
    generation = null
    if (Build.VERSION.SDK_INT >= 31 && old is TelephonyCallback) {
      runCatching { context.getSystemService(TelephonyManager::class.java)?.unregisterTelephonyCallback(old) }
    }
  }

  @RequiresApi(31)
  private class Listener : TelephonyCallback(), TelephonyCallback.DisplayInfoListener {
    override fun onDisplayInfoChanged(info: TelephonyDisplayInfo) {
      // An answer that was on its way when sharing stopped belongs to nobody.
      if (callback === this) generation = generationOf(info.networkType, info.overrideNetworkType)
    }
  }
}

/** What a status bar calls the network [type] that is to be shown as [shownAs] (TelephonyDisplayInfo's two values). */
@Suppress("DEPRECATION") // Android 11's own value for the fast kind of 5G beside 4G
internal fun generationOf(type: Int, shownAs: Int): String? = when {
  type == TelephonyManager.NETWORK_TYPE_NR -> "5G"
  shownAs == TelephonyDisplayInfo.OVERRIDE_NETWORK_TYPE_NR_NSA -> "5G"
  shownAs == TelephonyDisplayInfo.OVERRIDE_NETWORK_TYPE_NR_NSA_MMWAVE -> "5G"
  shownAs == TelephonyDisplayInfo.OVERRIDE_NETWORK_TYPE_NR_ADVANCED -> "5G"
  type == TelephonyManager.NETWORK_TYPE_LTE -> "4G"
  else -> null
}
